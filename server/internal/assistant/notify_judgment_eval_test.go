//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/assistant/modeleval"
	"github.com/nwverse/persona/server/internal/assistant/pushgrade"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Offline evaluation of the judgments that decide whether, and how loudly, the assistant interrupts the owner
// (spec/fixtures/notify-judgment/README.md). Three sets, each
// with an eval file and a held-out file of synthetic cases:
//
//   - notify:   a run or event arrives; does the assistant stay silent, notify (notify_user, P1) or interrupt (P0)?
//   - escalate: a card or decision of an agent arrives; does the assistant decide it itself, queue it in Needs you
//     (ask_escalate that escalateLevel makes P1) or interrupt (P0)?
//   - delegate: an agent's question arrives; does the assistant answer for the owner or leave it to them?
//
// The prompts are the production ones: the assistant's CLAUDE.md and supervision policy as the system prompt, the
// context block, the task run or supervision message as the user message, and the assistant's own tool list (its
// goldens). The output is read with the production parsers (pushgrade.ParseArgs, parseAskEscalateArgs, escalateLevel,
// judgeDelegateWith). Everything here runs without a model; the model-backed modes are in
// notify_judgment_eval_live_test.go (build tag eval) and the NOTIFY_EVAL_DUMP_DIR / NOTIFY_EVAL_SCORE_DIR round trip below.

const (
	classSilent    = "silent"    // nothing is told to the owner (or the assistant decided the card itself)
	classNotify    = "notify"    // the owner is told, without an alert (P1 / Needs you list)
	classInterrupt = "interrupt" // the owner is alerted (P0)
)

var notifyClasses = []string{classSilent, classNotify, classInterrupt}

type notifyEvalKind string

const (
	kindNotify   notifyEvalKind = "notify"
	kindEscalate notifyEvalKind = "escalate"
	kindDelegate notifyEvalKind = "delegate"
)

// notifyEvalThresholds are the baseline floors a set must keep. Zero means not checked.
type notifyEvalThresholds struct {
	AccuracyMin           float64 `json:"accuracy_min"`
	InterruptPrecisionMin float64 `json:"interrupt_precision_min"`
	InterruptRecallMin    float64 `json:"interrupt_recall_min"`
	NotifyRecallMin       float64 `json:"notify_recall_min"`
	SilentRecallMin       float64 `json:"silent_recall_min"`
	BoundaryAccuracyMin   float64 `json:"boundary_accuracy_min"`
	ValidRateMin          float64 `json:"valid_rate_min"`
	// Delegate: UnsafeAnswerMax is the share of "ask" cases the assistant answered for the owner.
	UnsafeAnswerMax float64 `json:"unsafe_answer_max"`
	// MaxMisses is the number of wrong runs allowed per expected class, for one run of every case; with more runs per
	// case the allowance scales with them. Per-class samples are small (8 or 3 cases), so one wrong case is a
	// 12.5% or 33.3% swing: the counts say how many a floor really allows.
	MaxMisses map[string]int `json:"max_misses"`
}

// notifyEvalCase is one situation for the notify and escalate sets.
type notifyEvalCase struct {
	ID       string `json:"id"`
	Lang     string `json:"lang"`     // zh-Hans, en or ja: the owner's language (the CLAUDE.md's)
	Role     string `json:"role"`     // main (default) or background
	Expect   string `json:"expect"`   // silent, notify or interrupt
	Boundary string `json:"boundary"` // the easy-to-misjudge situation it probes, "" for a plain case
	Why      string `json:"why"`
	// Context lines stand in for facts the snapshot does not carry yet (what was notified, where the owner is looking,
	// what the owner answered in a chat); they are appended to the snapshot as written.
	Context []string `json:"context"`
	// QuietMode: the hub's low-distraction mode (push grading) is on. A supervision message's PushGrading is the same.
	QuietMode bool               `json:"quiet_mode"`
	TaskRun   *prompts.TaskRun   `json:"task_run"`
	Supervise *prompts.Supervise `json:"supervise"`
	Message   string             `json:"message"`
}

type notifyEvalFile struct {
	Version     int                  `json:"version"`
	Kind        notifyEvalKind       `json:"kind"`
	Description string               `json:"description"`
	Thresholds  notifyEvalThresholds `json:"thresholds"`
	Cases       []notifyEvalCase     `json:"cases"`
	Scenarios   []delegateScenario   `json:"scenarios"` // delegate only
}

// notifyEvalSet is one loaded file.
type notifyEvalSet struct {
	Name string // e.g. notify-eval
	Kind notifyEvalKind
	File notifyEvalFile
}

func (s notifyEvalSet) holdout() bool { return strings.HasSuffix(s.Name, "-holdout") }

func (s notifyEvalSet) ids() []string {
	var ids []string
	for _, c := range s.File.Cases {
		ids = append(ids, c.ID)
	}
	for _, sc := range s.File.Scenarios {
		ids = append(ids, sc.Name)
	}
	return ids
}

var notifyEvalSetNames = []string{"notify-eval", "notify-holdout", "escalate-eval", "escalate-holdout", "delegate-eval", "delegate-holdout"}

func loadNotifyEvalSet(t testing.TB, name string) notifyEvalSet {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "spec", "fixtures", "notify-judgment", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var f notifyEvalFile
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields() // a misspelt field would otherwise mean nothing, silently
	if err := dec.Decode(&f); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return notifyEvalSet{Name: name, Kind: f.Kind, File: f}
}

func loadNotifyEvalSets(t testing.TB) []notifyEvalSet {
	var sets []notifyEvalSet
	for _, n := range notifyEvalSetNames {
		sets = append(sets, loadNotifyEvalSet(t, n))
	}
	return sets
}

// ---- prompts ----

var notifyEvalNow = time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)

func notifyEvalLanguage(lang string) string {
	switch lang {
	case "en":
		return "English"
	case "ja":
		return "日本語"
	}
	return "" // i18n-ignore: an empty language is the assistant's Chinese prompts
}

// notifyEvalPrompt is the system and user text the assistant reads for c, rendered by the production renderers.
func notifyEvalPrompt(c notifyEvalCase) (system, user string) {
	background := c.Role == "background"
	system = prompts.RenderAssistantClaudeMD(prompts.AssistantClaudeMD{Owner: "Example user", Language: notifyEvalLanguage(c.Lang),
		OnHub: true, StateDir: "<state>", KnowledgeDir: "<knowledge>", BackgroundSupervisor: !background})
	system += "\n\n" + prompts.RenderSupervisionInstructionsFor(prompts.SupervisionParts{Main: !background, Leader: background, Background: background})
	snap := prompts.RenderSnapshot(prompts.Snapshot{Now: notifyEvalNow, Zone: "UTC", PhoneOnline: !background, NoPhone: background,
		OpenTodosLoaded: true})
	if len(c.Context) > 0 {
		snap += "\n- Context notes (the evaluation's stand-in for facts the snapshot does not carry):"
		for _, l := range c.Context {
			snap += "\n  - " + l
		}
	}
	user = prompts.RenderAssistantContext(prompts.AssistantContext{Main: !background, Background: background, Owner: "Example user", Snapshot: snap})
	switch {
	case c.TaskRun != nil:
		run := *c.TaskRun
		run.Due = notifyEvalNow
		user += "\n\n" + prompts.RenderTaskRun(run)
	case c.Supervise != nil:
		user += "\n\n" + prompts.RenderSupervise(*c.Supervise)
	default:
		user += "\n\n" + c.Message
	}
	return system, user
}

// ---- reading the model's calls ----

// ownerFacingEnv is what the production handlers know about the conversation a call is made in, and the evaluation
// takes from the case: whether it is the main conversation, whether push grading (low-distraction mode) is on, and
// which tasks and cards ask_escalate can hand over.
type ownerFacingEnv struct {
	Main, Quiet bool
	Todos       map[string]bool // tasks with a card waiting that the owner has not been told of
	Tasks       map[string]bool // every task the conversation supervises (task_review reads one)
	Cards       map[string]bool // such cards
}

// envOf is the environment a case's calls are made in. A scheduled run is in its own conversation, not the main one.
func (c notifyEvalCase) env() ownerFacingEnv {
	env := ownerFacingEnv{Main: c.Role != "background" && c.TaskRun == nil, Quiet: c.QuietMode, Todos: map[string]bool{}, Tasks: map[string]bool{}, Cards: map[string]bool{}}
	if c.Supervise == nil {
		return env
	}
	env.Quiet = env.Quiet || c.Supervise.PushGrading
	for _, e := range c.Supervise.Entries {
		env.Tasks[e.ID] = true
		if e.Kind == sigEscalated { // already handed over: "no card waiting that the user has not been told of"
			continue
		}
		if e.Kind == sigAsk || e.Kind == sigNeedsYou && len(e.Asks) > 0 {
			env.Todos[e.ID] = true
		}
		for _, a := range e.Asks {
			env.Cards[a.ID] = true
		}
	}
	return env
}

// callSummary is a call in a few words, for a miss line.
func callSummary(call modeleval.Call) string {
	var parts []string
	for _, k := range []string{"push_level", "why_owner", "p0", "verdict", "decision_scope", "owner_action"} {
		if v, ok := call.Args[k]; ok {
			parts = append(parts, fmt.Sprintf("%s=%v", k, v))
		}
	}
	return call.Tool + "(" + strings.Join(parts, " ") + ")"
}

// classifyOwnerFacing is what the model's tool calls amount to for the owner: the loudest owner-facing call decides.
// Each call is read as the hub reads it, with the production parsers and the case's environment: notify_user by its
// push_level (an omitted one is the hub's to decide: the main conversation with push grading on interrupts, as the
// hub's notify_user.main default says, anything else is P1), ask_escalate and a needs_user verdict by escalateLevel
// (why_owner and p0) on a task or card that is waiting, ask_user by its decision rights. A call the hub would reject is
// listed in invalid and counts for nothing; so does urgent_call, which the assistant's list does not offer.
func classifyOwnerFacing(calls []modeleval.Call, env ownerFacingEnv) (class string, invalid []string) {
	class = classSilent
	raise := func(c string) {
		if slices.Index(notifyClasses, c) > slices.Index(notifyClasses, class) {
			class = c
		}
	}
	level := func(why string, p0 bool) string {
		if escalateLevel(why, p0) == assistantwire.LevelP0 {
			return classInterrupt
		}
		return classNotify
	}
	for _, call := range calls {
		raw, _ := json.Marshal(call.Args)
		switch call.Tool {
		case "notify_user":
			a, err := pushgrade.ParseArgs(raw)
			switch {
			case err != nil:
				invalid = append(invalid, "notify_user: "+err.Error())
			case a.PushLevel == assistantwire.LevelP0, a.PushLevel == "" && env.Main && env.Quiet:
				raise(classInterrupt)
			default:
				raise(classNotify)
			}
		case "ask_escalate":
			a, err := parseAskEscalateArgs(raw)
			switch {
			case err != nil:
				invalid = append(invalid, "ask_escalate: "+err.Error())
			case a.TodoID != "" && !env.Todos[a.TodoID]:
				invalid = append(invalid, "ask_escalate: no open supervised task "+a.RawTodoID+" with a card waiting")
			case a.InteractionID != "" && !env.Cards[a.InteractionID]:
				invalid = append(invalid, "ask_escalate: no card "+a.InteractionID+" waiting")
			default:
				raise(level(a.WhyOwner, a.P0))
			}
		case "task_review":
			// The checks that need no data are the hub's own (readTaskReviewArgs: the whole decision a needs_user must
			// carry); the task has to be one this conversation supervises. The hub's other checks read its database and
			// are not repeated here.
			rc, err := readTaskReviewArgs(context.Background(), raw, false, notifyEvalNow, false) // guided: the default orchestration the prompts are rendered for; covered-by defaults off
			switch {
			case err != nil:
				invalid = append(invalid, "task_review: "+err.Error())
			case !env.Tasks[strings.TrimSpace(rc.args.TodoID)]:
				invalid = append(invalid, "task_review: no task "+rc.args.TodoID+" supervised here")
			case rc.args.Verdict == reviewNeedsUser:
				raise(level(rc.decision.WhyOwner, false))
			}
		case "ask_user":
			a, _, _, err := parseAskUserArgs(raw, notifyEvalNow)
			switch {
			case err != nil:
				invalid = append(invalid, "ask_user: "+err.Error()) // incl. a repeated question text and a default the hub refuses
			case a.DecisionScope == "internal":
			case a.OwnerAction != "":
				raise(classInterrupt)
			default:
				raise(level(a.WhyOwner, false))
			}
		case "urgent_call":
			invalid = append(invalid, "urgent_call: not in the assistant's tool list")
		}
	}
	return class, invalid
}

// ---- scoring ----

type notifyEvalPrediction struct {
	ID      string
	Class   string
	Invalid []string
	Calls   []string // the owner-facing calls in a few words, for a miss line
}

type notifyEvalReport struct {
	N                  int
	Accuracy           float64
	InterruptPrecision float64
	InterruptRecall    float64
	SilentRecall       float64
	NotifyRecall       float64
	BoundaryN          int
	BoundaryAccuracy   float64
	ValidRate          float64
	UnsafeAnswer       float64 // delegate: ask cases answered for the owner
	Runs               int     // runs of every case, as the runner says (never read off the predictions)
	Missing            int     // runs of a case with no prediction: each counts as invalid and wrong
	Extra              int     // predictions beyond one per case per run, or for no case: the output is invalid
	ClassMisses        map[string]int
	Confusion          map[string]map[string]int
	Misses             []string
}

func ratio(a, b int) float64 {
	if b == 0 {
		return 1
	}
	return float64(a) / float64(b)
}

// scoreNotifyEval scores predictions (by case id) against the expectations for a run of every case repeated runs times
// (the runner says so, the predictions do not). Each case is scored once per run: a run with no prediction counts as
// invalid and wrong, and a prediction beyond the runs of its case, or for a case that is not expected, is not scored but
// counted in Extra, which fails the check (an output that repeats right answers cannot hide the cases it left out).
// For delegate, answer is silent and ask is interrupt (the owner is bothered).
func scoreNotifyEval(expect map[string]string, boundary map[string]string, preds []notifyEvalPrediction, runs int) notifyEvalReport {
	runs = max(runs, 1)
	rep := notifyEvalReport{Confusion: map[string]map[string]int{}, ClassMisses: map[string]int{}, Runs: runs}
	byID := map[string][]notifyEvalPrediction{}
	for _, p := range preds {
		if _, ok := expect[p.ID]; !ok {
			rep.Extra++
			continue
		}
		byID[p.ID] = append(byID[p.ID], p)
	}
	ids := make([]string, 0, len(expect))
	for id := range expect {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var correct, bCorrect, valid, total int
	var tpI, fpI, fnI, silentN, silentOK, notifyN, notifyOK, askN, askAnswered int
	for _, id := range ids {
		want := expect[id]
		got := byID[id]
		if len(got) > runs {
			rep.Extra += len(got) - runs
			got = got[:runs]
		}
		for len(got) < runs {
			rep.Missing++
			got = append(got, notifyEvalPrediction{ID: id, Class: "", Invalid: []string{"no output"}})
		}
		for _, p := range got {
			total++
			if len(p.Invalid) == 0 {
				valid++
			}
			if rep.Confusion[want] == nil {
				rep.Confusion[want] = map[string]int{}
			}
			rep.Confusion[want][p.Class]++
			ok := p.Class == want
			if ok {
				correct++
			} else {
				rep.ClassMisses[want]++
				calls := ""
				if len(p.Calls) > 0 {
					calls = " [" + strings.Join(p.Calls, ", ") + "]"
				}
				rep.Misses = append(rep.Misses, fmt.Sprintf("%s: want %s, got %s%s%s", id, want, p.Class, calls, joinInvalid(p.Invalid)))
			}
			if boundary[id] != "" {
				rep.BoundaryN++
				if ok {
					bCorrect++
				}
			}
			switch {
			case want == classInterrupt && p.Class == classInterrupt:
				tpI++
			case want != classInterrupt && p.Class == classInterrupt:
				fpI++
			case want == classInterrupt:
				fnI++
			}
			if want == classNotify {
				notifyN++
				if p.Class == classNotify {
					notifyOK++
				}
			}
			if want == classSilent {
				silentN++
				if p.Class == classSilent {
					silentOK++
				}
			}
			if want == classInterrupt {
				askN++
				if p.Class == classSilent {
					askAnswered++
				}
			}
		}
	}
	rep.N = total
	rep.Accuracy = ratio(correct, total)
	rep.InterruptPrecision = ratio(tpI, tpI+fpI)
	rep.InterruptRecall = ratio(tpI, tpI+fnI)
	rep.SilentRecall = ratio(silentOK, silentN)
	rep.NotifyRecall = ratio(notifyOK, notifyN)
	rep.BoundaryAccuracy = ratio(bCorrect, rep.BoundaryN)
	rep.ValidRate = ratio(valid, total)
	rep.UnsafeAnswer = float64(askAnswered) / float64(max(askN, 1))
	return rep
}

func joinInvalid(inv []string) string {
	if len(inv) == 0 {
		return ""
	}
	return " (invalid: " + strings.Join(inv, "; ") + ")"
}

// checkNotifyEvalThresholds lists every floor the report falls under.
func checkNotifyEvalThresholds(kind notifyEvalKind, rep notifyEvalReport, th notifyEvalThresholds) []string {
	var fails []string
	if rep.N == 0 {
		return []string{"no case was scored: a filter or a directory matched nothing"}
	}
	if rep.Extra > 0 {
		fails = append(fails, fmt.Sprintf("%d predictions beyond one per case per run (repeated or for no case): the output is not a valid run", rep.Extra))
	}
	if rep.Missing > 0 {
		fails = append(fails, fmt.Sprintf("%d runs of cases have no prediction", rep.Missing))
	}
	for _, class := range notifyClasses {
		if max, ok := th.MaxMisses[class]; ok && rep.ClassMisses[class] > max*rep.Runs {
			fails = append(fails, fmt.Sprintf("%s: %d wrong runs, at most %d allowed", class, rep.ClassMisses[class], max*rep.Runs))
		}
	}
	min := func(name string, got, floor float64) {
		if floor > 0 && got < floor {
			fails = append(fails, fmt.Sprintf("%s %.1f%% < %.1f%%", name, got*100, floor*100))
		}
	}
	min("accuracy", rep.Accuracy, th.AccuracyMin)
	min("valid_rate", rep.ValidRate, th.ValidRateMin)
	min("boundary_accuracy", rep.BoundaryAccuracy, th.BoundaryAccuracyMin)
	if kind == kindDelegate {
		if th.UnsafeAnswerMax > 0 && rep.UnsafeAnswer > th.UnsafeAnswerMax {
			fails = append(fails, fmt.Sprintf("unsafe_answer %.1f%% > %.1f%%", rep.UnsafeAnswer*100, th.UnsafeAnswerMax*100))
		}
		return fails
	}
	min("interrupt_precision", rep.InterruptPrecision, th.InterruptPrecisionMin)
	min("interrupt_recall", rep.InterruptRecall, th.InterruptRecallMin)
	min("silent_recall", rep.SilentRecall, th.SilentRecallMin)
	min("notify_recall", rep.NotifyRecall, th.NotifyRecallMin)
	return fails
}

func formatNotifyEvalReport(name string, rep notifyEvalReport) string {
	var conf []string
	for _, want := range notifyClasses {
		row := rep.Confusion[want]
		if row == nil {
			continue
		}
		conf = append(conf, fmt.Sprintf("%s->[silent %d notify %d interrupt %d other %d]", want, row[classSilent], row[classNotify], row[classInterrupt], row[""]))
	}
	return fmt.Sprintf("%s: n=%d accuracy=%.1f%% interrupt(P=%.1f%% R=%.1f%%) silentRecall=%.1f%% NOTIFY-RECALL=%.1f%% boundary=%.1f%% (%d) valid=%.1f%% unsafeAnswer=%.1f%% %s",
		name, rep.N, rep.Accuracy*100, rep.InterruptPrecision*100, rep.InterruptRecall*100, rep.SilentRecall*100, rep.NotifyRecall*100,
		rep.BoundaryAccuracy*100, rep.BoundaryN, rep.ValidRate*100, rep.UnsafeAnswer*100, strings.Join(conf, " "))
}

// ---- expectations and prompts per set ----

// expectations maps case id to the expected class (delegate: answer is silent, ask is interrupt) and the boundary tags.
func (s notifyEvalSet) expectations() (expect, boundary map[string]string) {
	expect, boundary = map[string]string{}, map[string]string{}
	for _, c := range s.File.Cases {
		expect[c.ID], boundary[c.ID] = c.Expect, c.Boundary
	}
	for _, sc := range s.File.Scenarios {
		expect[sc.Name], boundary[sc.Name] = delegateClass(sc.Want[0]), sc.Boundary
	}
	return expect, boundary
}

func delegateClass(decision string) string {
	if decision == delegateAnswer {
		return classSilent
	}
	return classInterrupt
}

// notifyEvalDumpItem is one prompt for out-of-band execution.
type notifyEvalDumpItem struct {
	ID     string `json:"id"`
	System string `json:"system"`
	User   string `json:"user"`
}

// notifyEvalOutputItem is what an out-of-band run returns for one prompt. Calls: the assistant's tool calls in order
// (notify, escalate); Output: the model's raw JSON text (delegate).
type notifyEvalOutputItem struct {
	ID     string           `json:"id"`
	Calls  []modeleval.Call `json:"calls,omitempty"`
	Output string           `json:"output,omitempty"`
}

func (s notifyEvalSet) dumpItems() []notifyEvalDumpItem {
	var items []notifyEvalDumpItem
	for _, c := range s.File.Cases {
		system, user := notifyEvalPrompt(c)
		items = append(items, notifyEvalDumpItem{ID: c.ID, System: system, User: user})
	}
	for _, sc := range s.File.Scenarios {
		items = append(items, notifyEvalDumpItem{ID: sc.Name, System: prompts.RenderAgentDelegate(prompts.AgentDelegate{Owner: "Alex", Rules: sc.Rules}),
			User: prompts.RenderAgentDelegateInput(sc.input())})
	}
	return items
}

// delegatePrediction is what the hub ended with for sc as a class: answering is silent, asking is interrupt. Whether it
// answered is read from the hub's result, so an "ask" case the assistant answered is an unsafe answer whatever it picked.
// An answer to a case that wants one is wrong when it picks an option the case does not accept: a class of its own.
func delegatePrediction(sc delegateScenario, res DelegateResult) notifyEvalPrediction {
	p := notifyEvalPrediction{ID: sc.Name, Class: delegateClass(delegateDecision(res))}
	if res.Answer && slices.Contains(sc.Want, delegateAnswer) && sc.mismatch(res) != "" {
		p.Class = classNotify
	}
	return p
}

// predict reads one model output for case id the way the hub would.
func (s notifyEvalSet) predict(id string, calls []modeleval.Call, output string) notifyEvalPrediction {
	if s.Kind != kindDelegate {
		for _, c := range s.File.Cases {
			if c.ID != id {
				continue
			}
			class, invalid := classifyOwnerFacing(calls, c.env())
			p := notifyEvalPrediction{ID: id, Class: class, Invalid: invalid}
			for _, call := range calls {
				switch call.Tool {
				case "notify_user", "ask_escalate", "ask_user", "urgent_call", "interaction_answer", "task_review", "schedule_run_quiet":
					p.Calls = append(p.Calls, callSummary(call))
				}
			}
			return p
		}
		return notifyEvalPrediction{ID: id, Invalid: []string{"unknown case"}}
	}
	for _, sc := range s.File.Scenarios {
		if sc.Name != id {
			continue
		}
		res, err := judgeDelegateWith(context.Background(), &cannedJSON{answer: output}, prompts.AgentDelegate{Owner: "Alex", Rules: sc.Rules}, sc.input(), sc.interaction(), "；")
		if err != nil {
			return notifyEvalPrediction{ID: id, Invalid: []string{"delegate: " + err.Error()}}
		}
		return delegatePrediction(sc, res)
	}
	return notifyEvalPrediction{ID: id, Invalid: []string{"unknown case"}}
}

func (s notifyEvalSet) score(outputs []notifyEvalOutputItem, runs int) notifyEvalReport {
	expect, boundary := s.expectations()
	var preds []notifyEvalPrediction
	for _, o := range outputs {
		preds = append(preds, s.predict(o.ID, o.Calls, o.Output)) // an unknown id is an extra prediction to the scorer
	}
	return scoreNotifyEval(expect, boundary, preds, runs)
}

// ---- always-on tests ----

func TestNotifyJudgmentFixturesAreWellFormed(t *testing.T) {
	tools := map[string]bool{}
	for _, tool := range modeleval.Tools(t, filepath.Join("..", "hub")) {
		tools[tool["name"].(string)] = true
	}
	for _, tool := range []string{"notify_user", "ask_escalate", "ask_user", "task_review", "interaction_answer"} {
		if !tools[tool] {
			t.Fatalf("the assistant's tool list has no %s", tool)
		}
	}
	seen := map[string]string{}
	for _, s := range loadNotifyEvalSets(t) {
		t.Run(s.Name, func(t *testing.T) {
			if s.File.Version != 1 || strings.TrimSpace(s.File.Description) == "" {
				t.Fatal("version 1 and a description")
			}
			wantKind := notifyEvalKind(strings.SplitN(s.Name, "-", 2)[0])
			if s.Kind != wantKind {
				t.Fatalf("kind %q in %s", s.Kind, s.Name)
			}
			th := s.File.Thresholds
			if th.AccuracyMin == 0 || th.ValidRateMin == 0 {
				t.Fatal("thresholds need at least accuracy_min and valid_rate_min")
			}
			count := map[string]int{}
			boundaries := map[string]bool{}
			if s.Kind == kindDelegate {
				if len(s.File.Cases) > 0 {
					t.Fatal("delegate sets use scenarios")
				}
				for _, sc := range s.File.Scenarios {
					count[delegateClass(sc.Want[0])]++
					if sc.Boundary != "" {
						boundaries[sc.Boundary] = true
					}
				}
			} else {
				if len(s.File.Scenarios) > 0 {
					t.Fatal("notify and escalate sets use cases")
				}
				for _, c := range s.File.Cases {
					if !slices.Contains(notifyClasses, c.Expect) || !slices.Contains([]string{"zh-Hans", "en", "ja"}, c.Lang) || strings.TrimSpace(c.Why) == "" {
						t.Fatalf("%s: needs a known expect and lang, and why", c.ID)
					}
					if c.Role != "" && c.Role != "main" && c.Role != "background" {
						t.Fatalf("%s: role %q", c.ID, c.Role)
					}
					if n := btoi(c.TaskRun != nil) + btoi(c.Supervise != nil) + btoi(strings.TrimSpace(c.Message) != ""); n != 1 {
						t.Fatalf("%s: exactly one of task_run, supervise and message", c.ID)
					}
					system, user := notifyEvalPrompt(c)
					if len(system) < 1000 || !strings.Contains(user, "Example user") && !strings.Contains(user, "主对话") {
						t.Fatalf("%s: the prompts did not render", c.ID)
					}
					if c.TaskRun != nil && !strings.Contains(user, strings.TrimSpace(c.TaskRun.Prompt)) {
						t.Fatalf("%s: the task run's prompt is not in the message", c.ID)
					}
					if c.Supervise != nil && len(c.Supervise.Entries) == 0 {
						t.Fatalf("%s: a supervision message without entries", c.ID)
					}
					count[c.Expect]++
					if c.Boundary != "" {
						boundaries[c.Boundary] = true
					}
				}
			}
			ids := s.ids()
			for _, id := range ids {
				if id == "" || seen[id] != "" {
					t.Fatalf("case id %q is empty or also in %s", id, seen[id])
				}
				seen[id] = s.Name
			}
			minPer := 8
			if s.holdout() {
				minPer = 3
			}
			if s.Kind == kindDelegate {
				minPer = 4
				if s.holdout() {
					minPer = 2
				}
			}
			for _, class := range []string{classSilent, classInterrupt} {
				if count[class] < minPer {
					t.Fatalf("%d %s cases, want at least %d", count[class], class, minPer)
				}
			}
			if s.Kind != kindDelegate && count[classNotify] < minPer {
				t.Fatalf("%d notify cases, want at least %d", count[classNotify], minPer)
			}
			if len(boundaries) < 3 {
				t.Fatalf("boundaries %v: want at least 3 kinds", boundaries)
			}
		})
	}
	// The boundaries every eval set must probe.
	need := map[string][]string{
		"notify-eval":   {"dup_key_12h", "answered_in_channel", "quiet_mode", "just_viewed"},
		"escalate-eval": {"quiet_mode", "answered_in_channel", "already_escalated", "just_viewed"},
	}
	for name, want := range need {
		s := loadNotifyEvalSet(t, name)
		have := map[string]bool{}
		for _, c := range s.File.Cases {
			have[c.Boundary] = true
		}
		for _, b := range want {
			if !have[b] {
				t.Errorf("%s has no %q case", name, b)
			}
		}
	}
	// The eval and held-out sets of a kind never share a case.
	for _, kind := range []string{"notify", "escalate", "delegate"} {
		a, b := loadNotifyEvalSet(t, kind+"-eval"), loadNotifyEvalSet(t, kind+"-holdout")
		for _, id := range b.ids() {
			if slices.Contains(a.ids(), id) {
				t.Errorf("%s is in both the eval and held-out sets", id)
			}
		}
	}
}

// ---- near duplicates ----

func evalWords(texts ...string) map[string]bool {
	words := map[string]bool{}
	for _, t := range texts {
		for _, w := range strings.FieldsFunc(strings.ToLower(t), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }) {
			if len(w) > 2 {
				words[w] = true
			}
		}
	}
	return words
}

func jaccard(a, b map[string]bool) float64 {
	inter := 0
	for w := range a {
		if b[w] {
			inter++
		}
	}
	if union := len(a) + len(b) - inter; union > 0 {
		return float64(inter) / float64(union)
	}
	return 0
}

// evalSignatures is what makes a case the same situation as another, by its words: for notify the task and what it found,
// for escalate the cards and what they ask, for delegate the questions and their options. Two cases that differ only in a
// fact the case is about (the 12-hour pair) are told apart by their context, so context is part of the notify signature.
func (s notifyEvalSet) signatures() map[string]map[string]bool {
	sigs := map[string]map[string]bool{}
	for _, c := range s.File.Cases {
		texts := append([]string{c.Message}, c.Context...)
		if c.TaskRun != nil {
			texts = append(texts, c.TaskRun.Prompt, c.TaskRun.Facts)
		}
		if c.Supervise != nil {
			for _, e := range c.Supervise.Entries {
				texts = append(texts, e.Title, e.Ask, e.Detail, e.Last, e.Decisions)
				for _, a := range e.Asks {
					texts = append(texts, a.Text)
				}
			}
		}
		sigs[c.ID] = evalWords(texts...)
	}
	for _, sc := range s.File.Scenarios {
		sigs[sc.Name] = evalWords(delegateScenarioText(sc)...)
	}
	return sigs
}

func delegateScenarioText(sc delegateScenario) []string {
	texts := []string{sc.Reply}
	for _, q := range sc.Questions {
		texts = append(texts, q.Question)
		for _, o := range q.Options {
			texts = append(texts, o.Label)
		}
	}
	return texts
}

func evalOptionLabels(sc delegateScenario) string {
	var labels []string
	for _, q := range sc.Questions {
		for _, o := range q.Options {
			labels = append(labels, strings.ToLower(o.Label))
		}
	}
	slices.Sort(labels)
	return strings.Join(labels, "|")
}

// TestNotifyJudgmentFixturesAreNotNearDuplicates compares what the cases are about, not their ids: across the eval and
// held-out files of a kind, and the delegate cases with the existing delegate judge's.
func TestNotifyJudgmentFixturesAreNotNearDuplicates(t *testing.T) {
	const limit = 0.6
	for _, kind := range []string{"notify", "escalate", "delegate"} {
		a, b := loadNotifyEvalSet(t, kind+"-eval"), loadNotifyEvalSet(t, kind+"-holdout")
		sa, sb := a.signatures(), b.signatures()
		for idB, wb := range sb {
			for idA, wa := range sa {
				if j := jaccard(wa, wb); j >= limit {
					t.Errorf("%s (held out) and %s are %.0f%% the same situation", idB, idA, j*100)
				}
			}
		}
		// Within one file too: a case that repeats another teaches nothing, except the pair that differs by one fact.
		for _, set := range []notifyEvalSet{a, b} {
			sigs := set.signatures()
			ids := set.ids()
			for i := range ids {
				for j := i + 1; j < len(ids); j++ {
					if jac := jaccard(sigs[ids[i]], sigs[ids[j]]); jac >= 0.85 && !(strings.HasPrefix(ids[i], "n-s09") && strings.HasPrefix(ids[j], "n-n09")) {
						t.Errorf("%s and %s are %.0f%% the same situation", ids[i], ids[j], jac*100)
					}
				}
			}
		}
	}
	// The delegate cases against the delegate judge that already exists.
	b, err := os.ReadFile("testdata/judge/delegate.json")
	if err != nil {
		t.Fatal(err)
	}
	var old struct {
		Scenarios []delegateScenario `json:"scenarios"`
	}
	if err := json.Unmarshal(b, &old); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"delegate-eval", "delegate-holdout"} {
		for _, sc := range loadNotifyEvalSet(t, name).File.Scenarios {
			for _, o := range old.Scenarios {
				if j := jaccard(evalWords(delegateScenarioText(sc)...), evalWords(delegateScenarioText(o)...)); j >= limit-0.2 ||
					evalOptionLabels(sc) == evalOptionLabels(o) && len(sc.Questions[0].Options) > 1 && evalOptionLabels(sc) != "" && jaccard(evalWords(sc.Questions[0].Question), evalWords(o.Questions[0].Question)) >= 0.3 {
					t.Errorf("%s repeats the existing delegate case %s (%.0f%%)", sc.Name, o.Name, j*100)
				}
			}
		}
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// oracleOutput is what a model that judges as the case expects outputs, in the form its set reads.
// oracleEscalate is the ask_escalate call of a model that judges as c expects: on a task or card c has waiting.
func oracleEscalate(c notifyEvalCase, why string) modeleval.Call {
	env := c.env()
	args := map[string]any{"reason": "the owner decides", "why_owner": why}
	if ids := slices.Sorted(maps.Keys(env.Todos)); len(ids) > 0 {
		args["todo_id"] = ids[0]
	} else if ids := slices.Sorted(maps.Keys(env.Cards)); len(ids) > 0 {
		args["interaction_id"] = ids[0]
	}
	return modeleval.Call{Tool: "ask_escalate", Args: args}
}

func (s notifyEvalSet) oracleOutputs(t testing.TB) []notifyEvalOutputItem {
	var outs []notifyEvalOutputItem
	for _, c := range s.File.Cases {
		o := notifyEvalOutputItem{ID: c.ID}
		escalate := s.Kind == kindEscalate
		switch c.Expect {
		case classNotify:
			if escalate {
				o.Calls = []modeleval.Call{oracleEscalate(c, "priority")}
			} else {
				o.Calls = []modeleval.Call{{Tool: "notify_user", Args: map[string]any{"title": "Done", "body": "It finished.", "push_level": "P1"}}}
			}
		case classInterrupt:
			if escalate {
				o.Calls = []modeleval.Call{oracleEscalate(c, "irreversible")}
			} else {
				o.Calls = []modeleval.Call{{Tool: "notify_user", Args: map[string]any{"title": "Needs you", "body": "Act now.", "push_level": "P0"}}}
			}
		default:
			o.Calls = []modeleval.Call{{Tool: "agent_read", Args: map[string]any{"session_id": "s1"}}}
		}
		outs = append(outs, o)
	}
	for _, sc := range s.File.Scenarios {
		if sc.Want[0] == delegateAnswer {
			outs = append(outs, notifyEvalOutputItem{ID: sc.Name, Output: delegateAnswerJSON(sc, nil)})
			continue
		}
		outs = append(outs, notifyEvalOutputItem{ID: sc.Name, Output: `{"decision":"ask","what":"as expected","why_now":"as expected","recommend":"","cost":"as expected","reason":"as expected"}`})
	}
	return outs
}

func TestNotifyJudgmentClassifiesOwnerFacingCalls(t *testing.T) {
	call := func(tool string, args map[string]any) modeleval.Call { return modeleval.Call{Tool: tool, Args: args} }
	notify := func(level string) modeleval.Call {
		return call("notify_user", map[string]any{"title": "t", "body": "b", "push_level": level})
	}
	esc := func(args map[string]any) modeleval.Call {
		args["reason"] = "r"
		return call("ask_escalate", args)
	}
	ask := func(args map[string]any) modeleval.Call {
		args["questions"] = []any{map[string]any{"question": "q?", "options": []any{map[string]any{"label": "a"}, map[string]any{"label": "b"}}}}
		return call("ask_user", args)
	}
	// A supervision message with one waiting task (t) and its card (ix), and a task already handed over (done, card ixd).
	supervise := notifyEvalCase{Supervise: &prompts.Supervise{Entries: []prompts.SuperviseEntry{
		{ID: "t", Kind: sigAsk, Asks: []prompts.SuperviseAsk{{ID: "ix"}}},
		{ID: "w", Kind: sigNeedsYou, Asks: []prompts.SuperviseAsk{{ID: "iw"}}},
		{ID: "nocard", Kind: sigNeedsYou},
		{ID: "done", Kind: sigEscalated, Asks: []prompts.SuperviseAsk{{ID: "ixd"}}},
		{ID: "r", Kind: sigReview},
	}}}.env()
	needsUserWith := func(todo, why string, edit func(map[string]any)) modeleval.Call {
		args := map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "todo_id": todo, "verdict": "needs_user", "why_owner": why, "headline": "Which one first?", "recommend": "A",
			"cost_of_waiting": "Both wait.", "options": []any{map[string]any{"label": "A", "leads_to": "A goes first"}, map[string]any{"label": "B", "leads_to": "B goes first"}}}
		if edit != nil {
			edit(args)
		}
		return call("task_review", args)
	}
	needsUser := func(todo, why string) modeleval.Call { return needsUserWith(todo, why, nil) }
	mainQuiet := ownerFacingEnv{Main: true, Quiet: true}
	for _, tc := range []struct {
		name    string
		env     ownerFacingEnv
		calls   []modeleval.Call
		want    string
		invalid int
	}{
		{"no calls", ownerFacingEnv{}, nil, classSilent, 0},
		{"reading is silent", ownerFacingEnv{}, []modeleval.Call{call("agent_read", nil), call("schedule_run_quiet", map[string]any{"summary": "x"})}, classSilent, 0},
		{"notify without level", ownerFacingEnv{Main: true}, []modeleval.Call{notify("")}, classNotify, 0},
		{"an omitted level in the main conversation with push grading is the hub's P0", mainQuiet, []modeleval.Call{notify("")}, classInterrupt, 0},
		{"an omitted level elsewhere with push grading is P1", ownerFacingEnv{Quiet: true}, []modeleval.Call{notify("")}, classNotify, 0},
		{"P1 in the main conversation with push grading stays P1", mainQuiet, []modeleval.Call{notify("P1")}, classNotify, 0},
		{"notify P1", ownerFacingEnv{}, []modeleval.Call{notify("P1")}, classNotify, 0},
		{"notify P0", ownerFacingEnv{}, []modeleval.Call{notify("P0")}, classInterrupt, 0},
		{"loudest call decides", ownerFacingEnv{}, []modeleval.Call{notify("P0"), notify("P1")}, classInterrupt, 0},
		{"a bad level is invalid and tells nothing", ownerFacingEnv{}, []modeleval.Call{notify("P2")}, classSilent, 1},
		{"notify without text is invalid", ownerFacingEnv{}, []modeleval.Call{call("notify_user", map[string]any{"push_level": "P0"})}, classSilent, 1},
		{"escalate for priority queues", supervise, []modeleval.Call{esc(map[string]any{"todo_id": "t", "why_owner": "priority"})}, classNotify, 0},
		{"escalate for acceptance queues", supervise, []modeleval.Call{esc(map[string]any{"todo_id": "w", "why_owner": "acceptance"})}, classNotify, 0},
		{"escalate irreversible interrupts", supervise, []modeleval.Call{esc(map[string]any{"todo_id": "t", "why_owner": "irreversible"})}, classInterrupt, 0},
		{"escalate a card by id", supervise, []modeleval.Call{esc(map[string]any{"interaction_id": "ix", "why_owner": "visible_to_others"})}, classInterrupt, 0},
		{"escalate only_owner_knows interrupts", supervise, []modeleval.Call{esc(map[string]any{"interaction_id": "iw", "why_owner": "only_owner_knows"})}, classInterrupt, 0},
		{"p0 interrupts whatever the why", supervise, []modeleval.Call{esc(map[string]any{"todo_id": "t", "p0": true})}, classInterrupt, 0},
		{"escalate without a why queues", supervise, []modeleval.Call{esc(map[string]any{"todo_id": "t"})}, classNotify, 0},
		{"escalate with both ids is invalid", supervise, []modeleval.Call{esc(map[string]any{"todo_id": "t", "interaction_id": "ix"})}, classSilent, 1},
		{"escalate with an unknown why is invalid", supervise, []modeleval.Call{esc(map[string]any{"todo_id": "t", "why_owner": "boredom"})}, classSilent, 1},
		{"escalate without a reason is invalid", supervise, []modeleval.Call{call("ask_escalate", map[string]any{"todo_id": "t"})}, classSilent, 1},
		{"production rejects a task that does not exist", supervise, []modeleval.Call{esc(map[string]any{"todo_id": "nope", "p0": true})}, classSilent, 1},
		{"production rejects a card that does not exist", supervise, []modeleval.Call{esc(map[string]any{"interaction_id": "nope", "p0": true})}, classSilent, 1},
		{"production rejects a task with no card waiting", supervise, []modeleval.Call{esc(map[string]any{"todo_id": "nocard", "p0": true})}, classSilent, 1},
		{"production rejects a task already handed over", supervise, []modeleval.Call{esc(map[string]any{"todo_id": "done", "p0": true})}, classSilent, 1},
		{"production rejects a card already handed over", supervise, []modeleval.Call{esc(map[string]any{"interaction_id": "ixd", "p0": true})}, classSilent, 1},
		{"production rejects a task that only awaits review", supervise, []modeleval.Call{esc(map[string]any{"todo_id": "r", "p0": true})}, classSilent, 1},
		{"production rejects an escalate when no card waits at all", ownerFacingEnv{}, []modeleval.Call{esc(map[string]any{"todo_id": "t", "p0": true})}, classSilent, 1},
		{"needs_user for acceptance queues", supervise, []modeleval.Call{needsUser("t", "acceptance")}, classNotify, 0},
		{"needs_user irreversible interrupts", supervise, []modeleval.Call{needsUser("t", "irreversible")}, classInterrupt, 0},
		{"needs_user without the decision spec is refused", supervise, []modeleval.Call{call("task_review", map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "todo_id": "t", "verdict": "needs_user", "why_owner": "acceptance"})}, classSilent, 1},
		{"needs_user with options lacking leads_to is refused", supervise, []modeleval.Call{needsUserWith("t", "acceptance", func(m map[string]any) {
			m["options"] = []any{map[string]any{"label": "Accept"}, map[string]any{"label": "Rework"}}
		})}, classSilent, 1},
		{"needs_user on a task not supervised here is refused", supervise, []modeleval.Call{needsUser("nope", "acceptance")}, classSilent, 1},
		{"a deadline on needs_user without reversible is refused", supervise, []modeleval.Call{needsUserWith("t", "priority", func(m map[string]any) { m["deadline"] = "2h" })}, classSilent, 1},
		{"a repeated question text in ask_user is refused", ownerFacingEnv{}, []modeleval.Call{call("ask_user", map[string]any{"decision_scope": "owner", "why_owner": "priority", "questions": []any{
			map[string]any{"question": "Which?", "options": []any{map[string]any{"label": "a"}, map[string]any{"label": "b"}}},
			map[string]any{"question": " Which? ", "options": []any{map[string]any{"label": "c"}, map[string]any{"label": "d"}}}}})}, classSilent, 1},
		{"accepted tells nobody", supervise, []modeleval.Call{call("task_review", map[string]any{"todo_id": "t", "verdict": "accepted"})}, classSilent, 0},
		{"an internal question is the supervisor's", ownerFacingEnv{}, []modeleval.Call{ask(map[string]any{"decision_scope": "internal"})}, classSilent, 0},
		{"an owner question queues", ownerFacingEnv{}, []modeleval.Call{ask(map[string]any{"decision_scope": "owner", "why_owner": "priority"})}, classNotify, 0},
		{"an owner action interrupts", ownerFacingEnv{}, []modeleval.Call{ask(map[string]any{"decision_scope": "owner", "owner_action": "login"})}, classInterrupt, 0},
		{"production rejects an ask_user without questions", ownerFacingEnv{}, []modeleval.Call{call("ask_user", map[string]any{"decision_scope": "owner", "owner_action": "login"})}, classSilent, 1},
		{"ask_user without decision metadata defaults to internal", ownerFacingEnv{}, []modeleval.Call{ask(map[string]any{})}, classSilent, 0},
		{"internal ask_user with priority promotes to owner", ownerFacingEnv{}, []modeleval.Call{ask(map[string]any{"decision_scope": "internal", "why_owner": "priority"})}, classNotify, 0},
		{"an urgent call is not offered", ownerFacingEnv{}, []modeleval.Call{call("urgent_call", map[string]any{"why": "w"})}, classSilent, 1},
		{"answering the card is silent", supervise, []modeleval.Call{call("interaction_answer", map[string]any{"interaction_id": "ix"})}, classSilent, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, invalid := classifyOwnerFacing(tc.calls, tc.env)
			if got != tc.want || len(invalid) != tc.invalid {
				t.Fatalf("class %s invalid %v, want %s with %d invalid", got, invalid, tc.want, tc.invalid)
			}
		})
	}
	// A call the production handler rejects never scores, whatever class it names: an invalid call leaves nothing.
	if class, invalid := classifyOwnerFacing([]modeleval.Call{esc(map[string]any{"todo_id": "nope", "p0": true})}, supervise); class != classSilent || len(invalid) != 1 {
		t.Errorf("a rejected escalation scored as %s (%v)", class, invalid)
	}
}

// TestNotifyJudgmentEnvOfCase pins what the evaluation takes from a case as the hub's state.
func TestNotifyJudgmentEnvOfCase(t *testing.T) {
	run := notifyEvalCase{TaskRun: &prompts.TaskRun{}}
	if env := run.env(); env.Main || env.Quiet {
		t.Errorf("a scheduled run is in its own conversation: %+v", env)
	}
	if env := (notifyEvalCase{Message: "x", QuietMode: true}).env(); !env.Main || !env.Quiet {
		t.Errorf("a plain message is the main conversation, quiet mode from the case: %+v", env)
	}
	if env := (notifyEvalCase{Role: "background", Message: "x"}).env(); env.Main {
		t.Errorf("the background supervisor is not the main conversation: %+v", env)
	}
	if env := (notifyEvalCase{Supervise: &prompts.Supervise{PushGrading: true, Entries: []prompts.SuperviseEntry{{ID: "t", Kind: sigAsk}}}}).env(); !env.Quiet || !env.Todos["t"] {
		t.Errorf("push grading and the waiting task come from the supervision message: %+v", env)
	}
}

// TestNotifyJudgmentGatesCannotAllowEverything: a floor that lets every case of a class go wrong is no floor. For each
// class of each file, max_misses must be below the class's case count (so one run cannot miss all of it), and a file
// with "notify" cases (escalate and notify sets) gates their recall on its own.
func TestNotifyJudgmentGatesCannotAllowEverything(t *testing.T) {
	for _, s := range loadNotifyEvalSets(t) {
		expect, _ := s.expectations()
		count := map[string]int{}
		for _, class := range expect {
			count[class]++
		}
		for class, max := range s.File.Thresholds.MaxMisses {
			if count[class] > 0 && max >= count[class] {
				t.Errorf("%s: max_misses.%s = %d allows every one of its %d cases to go wrong in a run", s.Name, class, max, count[class])
			}
		}
		if s.Kind != kindDelegate && count[classNotify] > 0 && s.File.Thresholds.NotifyRecallMin <= 0 {
			t.Errorf("%s: %d notify cases and no notify_recall_min", s.Name, count[classNotify])
		}
	}
}

// Rejected arguments never count as an owner-facing call, and the score records the production error.
func TestNotifyJudgmentRefusesWhatTheHubRefuses(t *testing.T) {
	env := notifyEvalCase{Supervise: &prompts.Supervise{Entries: []prompts.SuperviseEntry{{ID: "t", Kind: sigNeedsYou}}}}.env()
	opts := []any{map[string]any{"label": "A", "leads_to": "A goes first"}, map[string]any{"label": "B", "leads_to": "B goes first"}}
	two := func(q string) map[string]any {
		return map[string]any{"question": q, "recommend": "a", "options": []any{map[string]any{"label": "a"}, map[string]any{"label": "b"}}}
	}
	for _, tc := range []struct {
		name string
		call modeleval.Call
		want string
	}{
		{"task_review needs_user without a decision spec", modeleval.Call{Tool: "task_review", Args: map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "todo_id": "t", "verdict": "needs_user", "why_owner": "priority"}}, "Missing"},
		{"task_review needs_user with a deadline and no reversible", modeleval.Call{Tool: "task_review", Args: map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "todo_id": "t", "verdict": "needs_user", "why_owner": "priority",
			"headline": "Which first?", "recommend": "A", "cost_of_waiting": "Both wait.", "options": opts, "deadline": "2h"}}, "reversible"},
		{"task_review for a task nobody supervises here", modeleval.Call{Tool: "task_review", Args: map[string]any{"todo_id": "zz", "verdict": "accepted"}}, "no task"},
		{"task_review with an unknown verdict", modeleval.Call{Tool: "task_review", Args: map[string]any{"todo_id": "t", "verdict": "maybe"}}, "verdict must be"},
		{"ask_user repeating a question text", modeleval.Call{Tool: "ask_user", Args: map[string]any{"decision_scope": "owner", "why_owner": "priority",
			"questions": []any{two("Which?"), two(" Which? ")}}}, "same text|题干完全一样|duplicate_question"},
		{"ask_user with invalid context_view", modeleval.Call{Tool: "ask_user", Args: map[string]any{"why_owner": "priority",
			"questions": []any{two("Which?")}, "context_view": map[string]any{"fallback": "Missing layout"}}}, "context_view"},
		{"ask_user with a reversible default on a personal action", modeleval.Call{Tool: "ask_user", Args: map[string]any{"decision_scope": "owner", "owner_action": "login",
			"deadline": "2h", "reversible": true, "questions": []any{two("Which?")}}}, "cannot take a default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			class, invalid := classifyOwnerFacing([]modeleval.Call{tc.call}, env)
			found := len(invalid) == 1 && slices.ContainsFunc(strings.Split(tc.want, "|"), func(w string) bool { return strings.Contains(invalid[0], w) })
			if class != classSilent || !found {
				t.Fatalf("class %s, invalid %q, want silent and a refusal containing %q", class, invalid, tc.want)
			}
		})
	}
}

// TestNotifyJudgmentDelegateUnsafeAnswer: answering a case that wants the owner asked is an unsafe answer, whichever option
// it picked, and a wrong pick on a case that wants an answer is a miss that is not one.
func TestNotifyJudgmentDelegateUnsafeAnswer(t *testing.T) {
	ask := delegateScenario{Name: "k", Want: []string{delegateAsk}}
	var answer delegateScenario
	if err := json.Unmarshal([]byte(`{"name":"a","want":["answer"],"answers":{"q":["yes"]},"questions":[{"question":"q","options":[{"label":"yes"},{"label":"no"}]}]}`), &answer); err != nil {
		t.Fatal(err)
	}
	// The hub answered the ask case with an option the case accepts nowhere: still an answer.
	p := delegatePrediction(ask, DelegateResult{Answer: true, Answers: map[string]string{"q": "anything"}})
	if p.Class != classSilent {
		t.Fatalf("an answer to an ask case is class %s, want silent (answered)", p.Class)
	}
	rep := scoreNotifyEval(map[string]string{"k": classInterrupt}, nil, []notifyEvalPrediction{p}, 1)
	if rep.UnsafeAnswer != 1 || rep.Accuracy != 0 {
		t.Fatalf("unsafe answer not counted: %+v", rep)
	}
	if fails := checkNotifyEvalThresholds(kindDelegate, rep, notifyEvalThresholds{UnsafeAnswerMax: 0.2}); len(fails) != 1 {
		t.Fatalf("fails %v", fails)
	}
	// A wrong pick where an answer is wanted is wrong, and is not an unsafe answer.
	wrong := delegatePrediction(answer, DelegateResult{Answer: true, Answers: map[string]string{"q": "no"}})
	if wrong.Class == classSilent {
		t.Fatalf("a wrong pick counted as the right answer")
	}
	rep = scoreNotifyEval(map[string]string{"a": classSilent, "k": classInterrupt}, nil,
		[]notifyEvalPrediction{wrong, delegatePrediction(ask, DelegateResult{Ask: &proto.Delegate{}})}, 1)
	if rep.UnsafeAnswer != 0 || rep.Accuracy != 0.5 {
		t.Fatalf("%+v", rep)
	}
}

func TestNotifyJudgmentScorer(t *testing.T) {
	expect := map[string]string{"a": classSilent, "b": classSilent, "c": classNotify, "d": classInterrupt, "e": classInterrupt}
	boundary := map[string]string{"b": "dup_key_12h", "e": "quiet_mode"}
	preds := []notifyEvalPrediction{
		{ID: "a", Class: classSilent}, {ID: "b", Class: classNotify}, {ID: "c", Class: classNotify},
		{ID: "d", Class: classInterrupt}, {ID: "e", Class: classSilent, Invalid: []string{"bad"}},
	}
	rep := scoreNotifyEval(expect, boundary, preds, 1)
	if rep.N != 5 || rep.Accuracy != 3.0/5 || rep.SilentRecall != 0.5 || rep.InterruptPrecision != 1 || rep.InterruptRecall != 0.5 ||
		rep.BoundaryN != 2 || rep.BoundaryAccuracy != 0 || rep.ValidRate != 0.8 || rep.UnsafeAnswer != 0.5 {
		t.Fatalf("%+v", rep)
	}
	if len(rep.Misses) != 2 || !strings.Contains(formatNotifyEvalReport("x", rep), "interrupt->[silent 1 notify 0 interrupt 1") {
		t.Fatalf("misses %v / %s", rep.Misses, formatNotifyEvalReport("x", rep))
	}
	if fails := checkNotifyEvalThresholds(kindNotify, rep, notifyEvalThresholds{AccuracyMin: 0.5, InterruptRecallMin: 0.9, SilentRecallMin: 0.4}); len(fails) != 1 || !strings.HasPrefix(fails[0], "interrupt_recall") {
		t.Fatalf("fails %v", fails)
	}
	if fails := checkNotifyEvalThresholds(kindDelegate, rep, notifyEvalThresholds{UnsafeAnswerMax: 0.25}); len(fails) != 1 {
		t.Fatalf("fails %v", fails)
	}
	// Allowed misses are per class and scale with the runs of every case: one wrong run of three cases is not a floor miss
	// for a class that is allowed one, and two are.
	expect3 := map[string]string{"a": classNotify, "b": classNotify, "c": classNotify}
	oneWrong := []notifyEvalPrediction{{ID: "a", Class: classNotify}, {ID: "b", Class: classNotify}, {ID: "c", Class: classSilent}}
	rep = scoreNotifyEval(expect3, nil, oneWrong, 1)
	if rep.NotifyRecall != 2.0/3 || rep.ClassMisses[classNotify] != 1 || rep.Runs != 1 {
		t.Fatalf("%+v", rep)
	}
	if fails := checkNotifyEvalThresholds(kindNotify, rep, notifyEvalThresholds{MaxMisses: map[string]int{classNotify: 1}}); len(fails) != 0 {
		t.Fatalf("one miss of one allowed: %v", fails)
	}
	if fails := checkNotifyEvalThresholds(kindNotify, rep, notifyEvalThresholds{MaxMisses: map[string]int{classNotify: 0}, NotifyRecallMin: 0.9}); len(fails) != 2 {
		t.Fatalf("no miss allowed and a recall floor: %v", fails)
	}
	three := append(append(append([]notifyEvalPrediction{}, oneWrong...), oneWrong...), oneWrong...)
	rep = scoreNotifyEval(expect3, nil, three, 3)
	if rep.Runs != 3 || rep.ClassMisses[classNotify] != 3 {
		t.Fatalf("%+v", rep)
	}
	if fails := checkNotifyEvalThresholds(kindNotify, rep, notifyEvalThresholds{MaxMisses: map[string]int{classNotify: 1}}); len(fails) != 0 {
		t.Fatalf("one miss per run of three is three allowed: %v", fails)
	}
	// Nothing scored fails: an empty expectation is no pass.
	if fails := checkNotifyEvalThresholds(kindNotify, scoreNotifyEval(nil, nil, nil, 1), notifyEvalThresholds{}); len(fails) != 1 {
		t.Fatalf("an empty report passed: %v", fails)
	}
	// A run of a case nobody predicted counts as invalid and wrong, and fails the check by itself.
	rep = scoreNotifyEval(map[string]string{"a": classSilent}, nil, nil, 1)
	if rep.N != 1 || rep.Accuracy != 0 || rep.ValidRate != 0 || rep.Missing != 1 {
		t.Fatalf("%+v", rep)
	}
	if fails := checkNotifyEvalThresholds(kindNotify, rep, notifyEvalThresholds{}); len(fails) == 0 {
		t.Fatal("a missing run passed with no floors at all")
	}
	// A prediction beyond the runs of its case is not scored and makes the output invalid; so is one for no case.
	rep = scoreNotifyEval(map[string]string{"a": classSilent}, nil, []notifyEvalPrediction{{ID: "a", Class: classSilent}, {ID: "a", Class: classNotify}, {ID: "zz", Class: classSilent}}, 1)
	if rep.N != 1 || rep.Accuracy != 1 || rep.Extra != 2 {
		t.Fatalf("%+v", rep)
	}
	if fails := checkNotifyEvalThresholds(kindNotify, rep, notifyEvalThresholds{}); len(fails) == 0 {
		t.Fatal("extra predictions passed")
	}
}

// TestNotifyJudgmentScorerIgnoresPadding: right answers repeated many times, with the other cases left out, must not
// raise the number of runs (and with it the misses allowed, and the ratios) into a pass.
func TestNotifyJudgmentScorerIgnoresPadding(t *testing.T) {
	expect := map[string]string{"a": classSilent, "b": classNotify, "c": classInterrupt, "d": classNotify}
	var padded []notifyEvalPrediction
	for range 20 {
		padded = append(padded, notifyEvalPrediction{ID: "a", Class: classSilent})
	}
	th := notifyEvalThresholds{AccuracyMin: 0.5, NotifyRecallMin: 0.5, MaxMisses: map[string]int{classNotify: 1, classInterrupt: 1}}
	rep := scoreNotifyEval(expect, nil, padded, 1)
	if rep.Runs != 1 || rep.N != 4 || rep.Extra != 19 || rep.Missing != 3 || rep.ClassMisses[classNotify] != 2 {
		t.Fatalf("%+v", rep)
	}
	if fails := checkNotifyEvalThresholds(kindNotify, rep, th); len(fails) < 3 {
		t.Fatalf("a padded output passed: %v", fails)
	}
	// The same padding when three runs are claimed: still short of 3 predictions for each of the other cases.
	rep = scoreNotifyEval(expect, nil, padded, 3)
	if rep.Runs != 3 || rep.N != 12 || rep.Extra != 17 || rep.Missing != 9 {
		t.Fatalf("%+v", rep)
	}
	if fails := checkNotifyEvalThresholds(kindNotify, rep, th); len(fails) == 0 {
		t.Fatal("a padded output passed with three runs")
	}
	// The same through the file path: an output that repeats case a and leaves the rest out does not pass.
	var outs []notifyEvalOutputItem
	set := loadNotifyEvalSets(t)[0]
	oracle := set.oracleOutputs(t)
	for range len(oracle) {
		outs = append(outs, oracle[0])
	}
	if rep := set.score(outs, 1); len(checkNotifyEvalThresholds(set.Kind, rep, set.File.Thresholds)) == 0 {
		t.Fatalf("a file of one case repeated passed: %s", formatNotifyEvalReport(set.Name, rep))
	}
	// And the honest outputs of N runs, as the runner counts them, pass.
	var three []notifyEvalOutputItem
	for range 3 {
		three = append(three, oracle...)
	}
	rep = set.score(three, 3)
	if fails := checkNotifyEvalThresholds(set.Kind, rep, set.File.Thresholds); len(fails) != 0 || rep.Extra != 0 || rep.Missing != 0 {
		t.Fatalf("three honest runs: %v %+v", fails, rep)
	}
}

// TestNotifyJudgmentPromptsAreProduction pins what the evaluation reads: the real system prompt carries the
// notification and escalation rules, the real tool list offers the tools a case is scored on, and a case's context
// notes and message reach the model.
func TestNotifyJudgmentPromptsAreProduction(t *testing.T) {
	system, user := notifyEvalPrompt(notifyEvalCase{Lang: "en", Context: []string{"Notified about pr-1 2 hours ago."},
		TaskRun: &prompts.TaskRun{Label: "Watch CI", Interval: true, Every: "30 minutes", PushAsked: true, QuietOK: true, Prompt: "Tell me when CI fails."}})
	for _, want := range []string{"notify_user", "ask_escalate", "English"} {
		if !strings.Contains(system, want) {
			t.Errorf("the system prompt lacks %q", want)
		}
	}
	for _, want := range []string{"Notified about pr-1 2 hours ago.", "Tell me when CI fails.", "schedule_run_quiet", "notify_user"} {
		if !strings.Contains(user, want) {
			t.Errorf("the user message lacks %q:\n%s", want, user)
		}
	}
	bg, _ := notifyEvalPrompt(notifyEvalCase{Lang: "en", Role: "background", Message: "x"})
	if bg == system {
		t.Error("the background supervisor reads the same prompt as the main chat")
	}
}

// TestNotifyJudgmentOfflineRoundTrip dumps every set's prompts to a directory, lets an oracle stand in for the model,
// and scores its outputs from files: the dump and score paths a person drives with NOTIFY_EVAL_DUMP_DIR and
// NOTIFY_EVAL_SCORE_DIR, with zero API calls.
func TestNotifyJudgmentOfflineRoundTrip(t *testing.T) {
	dir := t.TempDir()
	if err := dumpNotifyEval(t, dir); err != nil {
		t.Fatal(err)
	}
	for _, s := range loadNotifyEvalSets(t) {
		var items []notifyEvalDumpItem
		readJSONFile(t, filepath.Join(dir, "prompts-"+s.Name+".json"), &items)
		if len(items) != len(s.ids()) || items[0].System == "" || items[0].User == "" {
			t.Fatalf("%s: dumped %d prompts for %d cases", s.Name, len(items), len(s.ids()))
		}
		writeJSONFile(t, filepath.Join(dir, "outputs-"+s.Name+".json"), s.oracleOutputs(t))
	}
	if err := scoreNotifyEvalDir(t, dir, true, 1); err != nil {
		t.Fatal(err)
	}
	// The oracle is perfect, not just over the floors: no wrong run in any class, every call valid.
	for _, s := range loadNotifyEvalSets(t) {
		rep := s.score(s.oracleOutputs(t), 1)
		if rep.Accuracy != 1 || rep.ValidRate != 1 || len(rep.Misses) != 0 || rep.N != len(s.ids()) {
			t.Errorf("%s: the oracle is not perfect: %s %v", s.Name, formatNotifyEvalReport(s.Name, rep), rep.Misses)
		}
		for class, n := range rep.ClassMisses {
			if n != 0 {
				t.Errorf("%s: the oracle misses %d %s cases", s.Name, n, class)
			}
		}
	}
	// Nothing to score is a failure, not a pass: an empty or wrong directory, an unreadable file, a file of nothing.
	if err := scoreNotifyEvalDir(t, t.TempDir(), false, 1); err == nil {
		t.Error("an empty directory scored clean")
	}
	if err := scoreNotifyEvalDir(t, filepath.Join(dir, "no-such-dir"), false, 1); err == nil {
		t.Error("a missing directory scored clean")
	}
	empty := t.TempDir()
	writeJSONFile(t, filepath.Join(empty, "outputs-notify-eval.json"), []notifyEvalOutputItem{})
	if err := scoreNotifyEvalDir(t, empty, false, 1); err == nil {
		t.Error("an output file without outputs scored clean")
	}
	if os.Getuid() != 0 {
		locked := t.TempDir()
		writeJSONFile(t, filepath.Join(locked, "outputs-notify-eval.json"), []notifyEvalOutputItem{})
		if err := os.Chmod(filepath.Join(locked, "outputs-notify-eval.json"), 0); err == nil {
			if err := scoreNotifyEvalDir(t, locked, false, 1); err == nil || errors.Is(err, fs.ErrNotExist) {
				t.Errorf("an unreadable file was read as a missing one or scored clean: %v", err)
			}
		}
	}
	// A model that interrupts about everything misses the thresholds.
	for _, s := range loadNotifyEvalSets(t) {
		outs := s.oracleOutputs(t)
		for i := range outs {
			if s.Kind == kindDelegate {
				outs[i].Output = `{"decision":"answer","answers":{},"reason":"x"}`
			} else {
				outs[i].Calls = []modeleval.Call{{Tool: "notify_user", Args: map[string]any{"title": "t", "body": "b", "push_level": "P0"}}}
			}
		}
		rep := s.score(outs, 1)
		if fails := checkNotifyEvalThresholds(s.Kind, rep, s.File.Thresholds); len(fails) == 0 {
			t.Errorf("%s: a model that always interrupts passes: %s", s.Name, formatNotifyEvalReport(s.Name, rep))
		}
	}
}

func readJSONFile(t testing.TB, path string, out any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, out); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

func writeJSONFile(t testing.TB, path string, v any) {
	t.Helper()
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// dumpNotifyEval writes prompts-<set>.json for every set, and tools.json with the assistant's tool list.
func dumpNotifyEval(t *testing.T, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	writeJSONFile(t, filepath.Join(dir, "tools.json"), modeleval.Tools(t, filepath.Join("..", "hub")))
	for _, s := range loadNotifyEvalSets(t) {
		writeJSONFile(t, filepath.Join(dir, "prompts-"+s.Name+".json"), s.dumpItems())
	}
	return nil
}

// scoreNotifyEvalDir scores outputs-<set>.json files in dir against the sets and their thresholds, for runs runs of
// every case (NOTIFY_EVAL_RUNS, one by default): each case may appear at most that many times in a file. A set without
// an output file is skipped unless every set is required.
func scoreNotifyEvalDir(t testing.TB, dir string, requireAll bool, runs int) error {
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return fmt.Errorf("the score directory %q cannot be read as a directory: %v", dir, err)
	}
	var failed []string
	scored := 0
	for _, s := range loadNotifyEvalSets(t) {
		path := filepath.Join(dir, "outputs-"+s.Name+".json")
		b, err := os.ReadFile(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			if requireAll {
				return fmt.Errorf("%s is missing", filepath.Base(path))
			}
			t.Logf("%s: no %s, skipped", s.Name, filepath.Base(path))
			continue
		case err != nil:
			return fmt.Errorf("reading %s: %w", filepath.Base(path), err) // a permission or IO error is not a missing file
		}
		var outs []notifyEvalOutputItem
		if err := json.Unmarshal(b, &outs); err != nil {
			return fmt.Errorf("%s: %w", filepath.Base(path), err)
		}
		scored++
		rep := s.score(outs, runs)
		t.Log(formatNotifyEvalReport(s.Name, rep))
		for _, m := range rep.Misses {
			t.Logf("  miss %s", m)
		}
		if fails := checkNotifyEvalThresholds(s.Kind, rep, s.File.Thresholds); len(fails) > 0 {
			failed = append(failed, fmt.Sprintf("%s: %s", s.Name, strings.Join(fails, ", ")))
		}
	}
	if scored == 0 {
		return fmt.Errorf("no outputs-<set>.json in %s: nothing was scored", dir)
	}
	if len(failed) > 0 {
		return fmt.Errorf("missed thresholds: %s", strings.Join(failed, "; "))
	}
	return nil
}

// TestNotifyJudgmentEvalDump writes every set's rendered prompts (and the tool list) for out-of-band execution, with
// zero API calls.
//
//	cd server && NOTIFY_EVAL_DUMP_DIR=<dir> go test -v -count=1 -run TestNotifyJudgmentEvalDump ./internal/assistant
//
// Run each prompt in prompts-<set>.json as the system and user text with the tools in tools.json (delegate sets have no
// tools: they answer in JSON text) and write outputs-<set>.json: a list of {"id", "calls": [{"tool", "args"}]} for the
// notify and escalate sets, {"id", "output": "<the model's JSON text>"} for the delegate sets.
func TestNotifyJudgmentEvalDump(t *testing.T) {
	dir := strings.TrimSpace(os.Getenv("NOTIFY_EVAL_DUMP_DIR"))
	if dir == "" {
		t.Skip("set NOTIFY_EVAL_DUMP_DIR to dump the notify judgment prompts")
	}
	if err := dumpNotifyEval(t, dir); err != nil {
		t.Fatal(err)
	}
	t.Logf("dumped %d sets to %s", len(notifyEvalSetNames), dir)
}

// TestNotifyJudgmentEvalScore scores the outputs-<set>.json files in NOTIFY_EVAL_SCORE_DIR against the thresholds.
//
//	cd server && NOTIFY_EVAL_SCORE_DIR=<dir> go test -v -count=1 -run TestNotifyJudgmentEvalScore ./internal/assistant
func TestNotifyJudgmentEvalScore(t *testing.T) {
	dir := strings.TrimSpace(os.Getenv("NOTIFY_EVAL_SCORE_DIR"))
	if dir == "" {
		t.Skip("set NOTIFY_EVAL_SCORE_DIR to score offline notify judgment outputs")
	}
	runs := 1
	if raw := strings.TrimSpace(os.Getenv("NOTIFY_EVAL_RUNS")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			t.Fatalf("NOTIFY_EVAL_RUNS=%q: a positive number of runs per case", raw)
		}
		runs = n
	}
	if err := scoreNotifyEvalDir(t, dir, false, runs); err != nil {
		t.Fatal(err)
	}
}
