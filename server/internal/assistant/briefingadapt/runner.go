// Package briefingadapt binds the daily briefing program to existing routine snapshots and delivery receipts.
//
//persona:layer application
package briefingadapt

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/modapi"
)

const ID = "briefing"

type Call func(context.Context, json.RawMessage, any) error
type Resolve func(context.Context) Call

func Installed(extensions func() any) Resolve {
	return func(ctx context.Context) Call {
		slot, ok := extmgr.BindInstallation(ctx, extensions(), ID)
		if !ok || !slot.OffersAPI(ID) {
			return nil
		}
		return func(ctx context.Context, data json.RawMessage, result any) error {
			ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			_, err := slot.CallJSON(ctx, http.MethodPost, "/prepare", data, "", result)
			return err
		}
	}
}

type taskReader interface {
	BotLang(context.Context) string
	WebBase(context.Context) string
	Location(context.Context) *time.Location
	FleetReady() bool
	FeishuPushesOn(context.Context) bool
	BoardRows(context.Context, string, string, time.Time) []modapi.BriefBoardRow
	OverviewDigest(context.Context, string, int) (assistantwire.OverviewDigest, error)
	FeishuCardChartsEnabled(context.Context) bool
	AskCopy(string, string) (modapi.BriefAsk, bool)
	TodayFinished(context.Context, time.Time, *time.Location) []modapi.BriefDone
	TodayFailures(context.Context, time.Time, *time.Location) ([]modapi.BriefFailure, int)
	NorthStar(context.Context, time.Time, *time.Location, string) modapi.BriefNorthStar
	Confirmations(context.Context, time.Time, *time.Location, string) modapi.BriefConfirmations
	Leaders(context.Context, time.Time) []modapi.BriefLeader
	Directions(context.Context, time.Time, string, string) ([]modapi.BriefDirection, []modapi.BriefDisabledRoutine)
	Captures(context.Context, string, time.Time) []string
	TopicProgress(context.Context, string) []assistantwire.ConversationTopicProgress
	LinkMachine(string) string
	TaskBriefDigest(context.Context, time.Time, *time.Location, bool) ([]modapi.BriefTask, []modapi.BriefTask)
	SetupFor(context.Context, time.Time, *time.Location, string, string) *modapi.BriefSetup
	SetupTold(*modapi.BriefSetup, time.Time)
}

type todoReader interface {
	OpenProgressTodos(context.Context) []modapi.BriefTodoProgress
	DeferredSupervision(context.Context, time.Time) []modapi.BriefDeferredSupervision
	TodoTitle(string) (string, bool)
	StalePRFollowups(context.Context, time.Time, string) []modapi.BriefPRFollowup
	SupervisionBriefed(context.Context, []string, time.Time)
}

type inboxReader interface {
	FollowingSignals(context.Context) []modapi.BriefInboxSignal
	SourceSyncFacts(context.Context, time.Time, string) []string
}

type laterReader interface {
	Rows(context.Context, string, string, time.Time, int) ([]modapi.BriefBoardRow, int)
}

type dayReader interface {
	TodaysRecordings(context.Context, time.Time, *time.Location) []modapi.BriefDayRecording
}

type schedule interface {
	MorningFactsDue(context.Context, int) bool
	ClaimFallbackReceipt(context.Context, string) bool
	RetryNotStarted(string, modapi.BriefScheduleRun)
}

type feedWriter interface {
	AppendOnce(context.Context, string, string, string, string, any) error
}

type channels interface {
	ResolveFallbackTarget(context.Context, modapi.BriefTaskInfo, modapi.BriefScheduleRun) (string, modapi.BriefDevice, bool)
	PostMirror(context.Context, assistantwire.LarkMirror, string, []*assistantwire.BotCard, []string, string, func())
	SendFallback(context.Context, modapi.BriefFallbackSend)
	MarkListed(*modapi.BriefSnapshot)
}

type rendering interface {
	RenderBriefFacts(modapi.BriefFacts) string
	RenderNorthStarFacts([]string) string
	BriefDayRunes(*modapi.BriefDay) int
	BoardRowMarkdown(string, int, modapi.BriefBoardRow) string
	OpenStageBar(string, string) string
	BoardRowPlain(string, int, modapi.BriefBoardRow) string
	Translate(string, string, map[string]any) string
	StripContext(string) string
}

type Runner struct {
	resolve  Resolve
	logf     func(string, ...any)
	source   factSource
	tasks    taskReader
	todos    todoReader
	schedule schedule
	delivery delivery
	prompts  rendering
	book     book
}

func New(resolve Resolve, logf func(string, ...any), tasks taskReader, todos todoReader, inbox inboxReader, later laterReader, day dayReader, timer schedule, feed feedWriter, post channels, prompts rendering) *Runner {
	return &Runner{resolve: resolve, logf: logf, tasks: tasks, todos: todos, schedule: timer, prompts: prompts,
		source: hostFacts{tasks: tasks, todos: todos, inbox: inbox, later: later, dayRecap: day}, delivery: newDelivery(timer, feed, post)}
}

func (r *Runner) Enabled(ctx context.Context) bool {
	return r != nil && r.resolve(ctx) != nil
}
