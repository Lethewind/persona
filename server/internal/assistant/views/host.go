// Package views is the assistant's conversation cards and pages (docs/assistant/assistant-views.md,
// docs/assistant/dashboards.md): the view tools and their stored cards, the card actions and their delivery, the inline
// views a reply carries and the problems they tell the conversation's next message (view_errors.go), the pages
// (Dashboards: the page tool, their UI, events, taps, alerts, Overview cards, history and refresh) and the timeline's
// highlights and importance judge. It moved out of the root package as one component (#23800): it reaches the rest of
// the assistant only through its Host, and the root reaches it only through its exported methods.
//
//persona:layer application
package views

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/saved"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what the views take from the rest of the assistant: the platform's base, and what they ask of the other
// parts, each the root Service's member or helper it names (docs/server/architecture.md "The assistant root
// package"). The root's views_wire.go implements it.
type Host interface {
	platform.Base
	platform.Routes
	platform.SessionLookup

	// AgentCallerSpace is Service.agentCallerSpace.
	AgentCallerSpace(ctx context.Context, machine string, self string) string
	// ArmPageRoutine is the page routines' Arm (pageroutine.Component).
	ArmPageRoutine(ctx context.Context, id string, routineID string, now time.Time)
	// AssistantID is Service.id.
	AssistantID() string
	// BroadcastFeedItem is Service.broadcastFeedItem.
	BroadcastFeedItem(ctx context.Context, conversation string, item assistantwire.FeedItem)
	// BusyTaskRun is the page routines' BusyRun (pageroutine.Component).
	BusyTaskRun(ctx context.Context, id string, err error) (proto.Session, bool)
	// CanonicalMachine returns the machine ID used by the manager.
	CanonicalMachine(machine string) string
	// ConfirmOutboundOrErr is Service.confirmOutboundOrErr.
	ConfirmOutboundOrErr(ctx context.Context, machine string, self string, targetMachine string, targetSession string, tool string, text string, summary string, args json.RawMessage, nothing string) error
	// ConversationAvailable is Service.conversationAvailable.
	ConversationAvailable(ctx context.Context, machine string, id string) error
	// ConversationEvent is Service.conversationEvent.
	ConversationEvent(ctx context.Context, conversation string, ev any)
	// ConversationSpace is Service.conversationSpace.
	ConversationSpace(ctx context.Context, id string) (string, bool)
	// DashboardsSetting is Service.dashboardsSetting.
	DashboardsSetting(ctx context.Context) bool
	// DenyMainRead is Service.denyMainRead.
	DenyMainRead(ctx context.Context, space string) bool
	// DetachPendingApprovalsOnOwnerMessage is Service.detachPendingApprovalsOnOwnerMessage.
	DetachPendingApprovalsOnOwnerMessage(machine string, session string)
	// ExitRedacts is Service.exitRedacts.
	ExitRedacts(ctx context.Context, text string, sid string, space string) bool
	// GuestOf is Service.guestOf.
	GuestOf(ctx context.Context, machine string, session string) ([]string, bool, error)
	// HealthCardAction is Service.healthCardAction.
	HealthCardAction(w http.ResponseWriter, r *http.Request, st ViewActionStore, conversation string, key string, in wire.ViewActionInput)
	// IsBackground is Service.isBackground.
	IsBackground(ctx context.Context, id string) bool
	// IsTimelineImportanceEligible is Service.isTimelineImportanceEligible.
	IsTimelineImportanceEligible(ctx context.Context, machine string, sid string) bool
	// LastTurnAPIError is Service.lastTurnAPIError.
	LastTurnAPIError(ctx context.Context, machine string, sid string) string
	// LoadHighlightItemMeta is Service.loadHighlightItemMeta.
	LoadHighlightItemMeta(ctx context.Context, machine string, session string, history string, inputs []proto.UserInputPosition, stars []saved.Star) map[string]db.ConversationItemSummary
	// MainChat is Service.mainChat.
	MainChat(ctx context.Context) (string, string)
	// OpenTaskPlansForSession is Service.openTaskPlansForSession.
	OpenTaskPlansForSession(ctx context.Context, session string) []time.Time
	// OutwardReader is Service.outwardReader.
	OutwardReader(ctx context.Context, machine string, session string) bool
	// OwnerInterjects is Service.ownerInterjects.
	OwnerInterjects(id string, params map[string]any)
	// OwnerWordsProgress is Service.ownerWordsProgress.
	OwnerWordsProgress() modapi.OwnerWordsProgressPort
	// PageRoutineDeleted is the page routines' Deleted (pageroutine.Component).
	PageRoutineDeleted(ctx context.Context, id string, routineID string)
	// PageRoutineGrant is the page routines' Grant (pageroutine.Component), including the exact current-run identity.
	PageRoutineGrant(ctx context.Context, machine string, session string, id string, routinePage string, action string, pageID string, listing bool) (*db.AssistantPageRow, string, string, string, error)
	// PageRoutineOf is the page routines' Of (pageroutine.Component).
	PageRoutineOf(ctx context.Context, machine string, session string) (string, string, bool, error)
	// PageRoutineRemoved is the page routines' Removed (pageroutine.Component).
	PageRoutineRemoved(ctx context.Context, id string, routineID string)
	// PageRoutineRestored is the page routines' Restored (pageroutine.Component).
	PageRoutineRestored(ctx context.Context, id string, routineID string)
	// PageRoutineRule is the page routines' Rule (pageroutine.Component).
	PageRoutineRule(ctx context.Context, id string, l i18n.Lang) string
	// PageRoutineTimes is the page routines' Times (pageroutine.Component).
	PageRoutineTimes(ctx context.Context, id string) (time.Time, time.Time, time.Time, bool)
	// PendingInteractionsForSession is Service.pendingInteractionsForSession.
	PendingInteractionsForSession(machine string, session string) []proto.Interaction
	// PushPageAlert is Service.pushPageAlert.
	PushPageAlert(ctx context.Context, n assistantwire.Notification)
	// ReadTimelineImportanceItems is Service.readTimelineImportanceItems.
	ReadTimelineImportanceItems(ctx context.Context, machine string, sid string, wantHistory string, wantTurns int, allowLiveFallback bool) (string, []proto.Item, bool)
	// RedactedNotice is Service.redactedNotice.
	RedactedNotice(ctx context.Context, l i18n.Lang, space string) (string, string)
	// RoutineConversation is the page routines' RoutineConversation (pageroutine.Component).
	RoutineConversation(ctx context.Context, machine string, session string) (bool, error)
	// RunTaskNow is Service.runTaskNow.
	RunTaskNow(ctx context.Context, id string, now time.Time) (proto.Session, error)
	// SameMachine is Service.sameMachine.
	SameMachine(a string, b string) bool
	// SendModel is Service.sendModel.
	SendModel(ctx context.Context, machine string, sid string, p map[string]any, lang i18n.Lang) error
	// SendOnce is Service.sendOnce.
	SendOnce(ctx context.Context, machine string, params map[string]any) error
	// ShowInSidebar is Service.showInSidebar.
	ShowInSidebar(ctx context.Context, keys []string) error
	// SupervisionHoldKey is Service.supervisionHoldKey.
	SupervisionHoldKey(ctx context.Context, self string) string
	// TimelineHighlightsEnabled is Service.timelineHighlightsEnabled.
	TimelineHighlightsEnabled(ctx context.Context) bool
	// TimelineImportanceFingerprint is Service.timelineImportanceFingerprint.
	TimelineImportanceFingerprint(ctx context.Context) (string, error)
	// TimelineImportancePurposeModel is Service.timelineImportancePurposeModel.
	TimelineImportancePurposeModel() *ai.Client
	// UserSpoke is Service.UserSpoke.
	UserSpoke(ctx context.Context, r assistantwire.SessionRef)
	// WaitTurnEndTracked is Service.waitTurnEndTracked.
	WaitTurnEndTracked(ctx context.Context, machine string, sid string, onReady func(), rebuilt bool, baselines ...scheduledrun.Baseline) (bool, bool)
	// ZoneName is Service.zoneName.
	ZoneName(ctx context.Context) string

	// The root's request, model-error and card-action rules the views apply as the rest of the assistant does.

	// InfoTagFailure is the root's infoTagFailure: why a model call failed, never the text.
	InfoTagFailure(err error) string
	// ModelPaused is the root's modelPaused: the model's connection is held; quota: its quota is used up.
	ModelPaused(err error) (paused, quota bool)
	// ViewActionRetryable is the root's viewActionRetryable: a card action's failed delivery is tried again, and the
	// words for what it waits on.
	ViewActionRetryable(l i18n.Lang, err error) (bool, string)
}

// Component is the assistant's conversation cards, pages and timeline highlights, with the state that was the
// Service's.
type Component struct {
	host                      Host
	inlineFull                inlineFullBook              // views_inline.go: truncated replies whose full text was already scanned
	inlineReconcile           inlineReconcileState        // views_inline.go: coalesced working-session inline-view reconciles and bounded retries
	pages                     pagesRuntime                // pages_actions.go, pages_events.go: the pages' events, taps and turns (Dashboards)
	timelineImportanceChat    timelineImportanceChatModel // nil: purposeModel("timeline.importance"); tests may supply one
	timelineImportanceChatFP  string                      // valid only for the lifetime of the installed chat override
	timelineImportanceEvents  timelineHighlightsNotifications
	timelineImportanceWorkers timelineImportanceWorkerBook
	viewActions               viewActionWakeBook // view_actions.go: pending card actions waiting for their conversation
	viewEvents                viewNotifications  // views.go: only coalesced notifications; contents are stored first
	viewMemo                  viewMemo           // views.go: encoded cards for the feed snapshot, checked against the database
}

// New is the views component on h, its books empty as the Service's were.
func New(h Host) *Component { return &Component{host: h} }
