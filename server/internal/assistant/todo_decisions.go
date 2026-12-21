package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/ownerwait"
	"github.com/nwverse/persona/server/internal/assistant/todo/visual"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// A todo's decision record (#1618, docs/assistant/todos.md "Decision records"): the calls the user made on it, written by hand in the
// todo or from their answers to the question cards of the agents working on it (interaction.resolved), and handed to
// every agent the todo is given to (assistant.todo_handoff).

const decisionTextMax = 4000 // a question, a choice or a reason

var errNoDecisionStore = errors.New("decisions need the hub's database")

func (s *Service) todoDecisionRoutes() {
	// GET /api/v1/todos/{id}/decisions[?all=1]: the decisions in effect, oldest first; all=1 adds the superseded ones.
	s.handleTodoAndTask("GET /api/v1/todos/{id}/decisions", assistantwire.RouteTaskListDecisions, func(w http.ResponseWriter, r *http.Request) {
		st, id, ok := s.decisionTodo(w, r)
		if !ok {
			return
		}
		all := r.URL.Query().Get("all")
		list, err := st.ListTodoDecisions(r.Context(), id, all == "1" || all == "true")
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		type decisionView struct {
			db.TodoDecisionRow
			PhaseCompletedAt *time.Time `json:"phase_completed_at,omitempty"`
		}
		todo, hasTodo := s.todoNow(id)
		views := make([]decisionView, 0, len(list))
		var earlierLabel string
		for _, row := range list {
			view := decisionView{TodoDecisionRow: row}
			if at, ok := completionOfDecision(row); ok {
				view.PhaseCompletedAt = &at
				if _, earlier := earlierOutcomeSummary(todo, row); hasTodo && earlier {
					if earlierLabel == "" {
						earlierLabel = i18n.T(s.requestLang(r), "assistant-tasks.earlier_phase_outcome")
					}
					view.Question = earlierLabel
				}
			}
			views = append(views, view)
		}
		apierr.WriteJSON(w, map[string]any{"decisions": views})
	})

	// POST /api/v1/todos/{id}/decisions: write one {question, choice, reason?, supersedes_id?, source?, ref?}. A device
	// writes one by hand (source manual, the default), an outcome, or on a concern the report of its outcome to the owner
	// (source reported: choice is what they were told; question defaults to the concern's title; it closes the concern,
	// concerns.go); an extension (todos.write) writes only outcomes,
	// such as a scheduler's acceptance evidence, never the user's decisions and never superseding one. ref (an
	// extension's, at most decisionRefMax runes, no '#') makes the write idempotent: the same ref and question is
	// written once, and a replay answers inserted false.
	s.handleTodoAndTask("POST /api/v1/todos/{id}/decisions", assistantwire.RouteTaskRecordDecision, func(w http.ResponseWriter, r *http.Request) {
		if !todoWriter(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
			return
		}
		st, id, ok := s.decisionTodo(w, r)
		if !ok {
			return
		}
		var in struct {
			Question     string `json:"question"`
			Choice       string `json:"choice"`
			Reason       string `json:"reason"`
			SupersedesID string `json:"supersedes_id"`
			Source       string `json:"source"`
			Ref          string `json:"ref"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if strings.TrimSpace(in.Source) == db.DecisionReported {
			s.reportConcernRoute(w, r, id, in.Choice)
			return
		}
		row := db.TodoDecisionRow{ID: "dec_" + randomHex(8), TodoID: id, Question: decisionText(in.Question),
			Choice: decisionText(in.Choice), Reason: decisionText(in.Reason), Source: db.DecisionManual,
			SupersedesID: strings.TrimSpace(in.SupersedesID), CreatedAt: decisionNow()}
		if err := decisionOrigin(r, &row, strings.TrimSpace(in.Source), strings.TrimSpace(in.Ref)); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if _, findingDrop := findingDropID(row.Question); findingDrop && ownerFindingDropRequest(r) &&
			row.Source == db.DecisionManual && row.SourceMachine == "" && row.Choice == "Drop" {
			// A model can relay an answer and write a manual decision, but this
			// provenance is minted only for a direct owner-app decision.
			row.SourceMessage = findingOwnerDecisionPrefix + row.ID
		}
		if row.Question == "" || row.Choice == "" {
			apierr.Write(w, http.StatusBadRequest, errors.New("question and choice cannot be empty"))
			return
		}
		inserted, err := s.saveTodoDecision(r.Context(), st, row)
		if err != nil {
			decisionErr(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"decision": row, "inserted": inserted})
	})

	// PATCH /api/v1/todos/{id}/decisions/{did}: {supersedes_id}: mark it as replacing an earlier decision ("" undoes it).
	s.handleTodoAndTask("PATCH /api/v1/todos/{id}/decisions/{did}", assistantwire.RouteTaskEditDecision, func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
			return
		}
		st, id, ok := s.decisionTodo(w, r)
		if !ok {
			return
		}
		var in struct {
			SupersedesID *string `json:"supersedes_id"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if in.SupersedesID == nil {
			apierr.Write(w, http.StatusBadRequest, errors.New("supersedes_id is required"))
			return
		}
		at := decisionNow()
		row, err := st.SetTodoDecisionSupersedes(r.Context(), id, r.PathValue("did"), strings.TrimSpace(*in.SupersedesID), at)
		if err != nil {
			decisionErr(w, err)
			return
		}
		s.decisionsChanged(r.Context(), id, at)
		apierr.WriteJSON(w, map[string]any{"decision": row})
	})
}

func (s *Service) saveTodoDecision(ctx context.Context, st todoStore, row db.TodoDecisionRow) (bool, error) {
	inserted, err := s.insertDecision(ctx, st, row)
	if err == nil && inserted {
		s.decisionsChanged(ctx, row.TodoID, row.CreatedAt)
	}
	return inserted, err
}

// reportConcernRoute is POST …/decisions {source: "reported", choice}: a device writes the report of concern id's
// outcome, which closes it. Only a device (an extension never reports to the owner for the main conversation).
func (s *Service) reportConcernRoute(w http.ResponseWriter, r *http.Request, id, choice string) {
	if r.Header.Get(RoleHeader) == roleExtension {
		apierr.Write(w, http.StatusBadRequest, errors.New("an extension writes outcomes only"))
		return
	}
	t, closed, err := s.reportConcern(r.Context(), id, choice, "", "")
	switch {
	case errors.Is(err, db.ErrTodoNotFound):
		apierr.Write(w, http.StatusNotFound, err)
	case errors.Is(err, db.ErrNotConcern):
		apierr.Write(w, http.StatusBadRequest, errors.New("source reported is for a concern only"))
	case errors.Is(err, errEmptyReport):
		apierr.Write(w, http.StatusBadRequest, err)
	case err != nil:
		apierr.Write(w, http.StatusInternalServerError, err)
	default:
		apierr.WriteJSON(w, map[string]any{"todo": t, "closed": closed})
	}
}

// decisionTodo is the store and the request's todo id once the todos are loaded and it is one of them; otherwise it
// answers.
func (s *Service) decisionTodo(w http.ResponseWriter, r *http.Request) (todoStore, string, bool) {
	st := s.todoDB()
	if st == nil {
		apierr.Write(w, http.StatusServiceUnavailable, errNoDecisionStore)
		return nil, "", false
	}
	if err := s.ensureTodosLoaded(r.Context()); err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
		return nil, "", false
	}
	id := r.PathValue("id")
	if _, ok := s.todoNow(id); !ok {
		apierr.Write(w, http.StatusNotFound, errors.New("todo not found"))
		return nil, "", false
	}
	return st, id, true
}

func decisionErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrTodoNotFound), errors.Is(err, db.ErrDecisionNotFound):
		apierr.Write(w, http.StatusNotFound, err)
	case errors.Is(err, db.ErrDecisionSupersede):
		apierr.Write(w, http.StatusBadRequest, err)
	default:
		apierr.Write(w, http.StatusInternalServerError, err)
	}
}

// decisionRefMax bounds an extension's ref.
const decisionRefMax = 200

// ownerFindingDropRequest reports whether r is a validated non-extension owner-app
// request allowed to mint owner-finding-drop provenance.
func ownerFindingDropRequest(r *http.Request) bool {
	return r.Header.Get(RoleHeader) == roleFull &&
		strings.TrimSpace(r.Header.Get(ExtensionHeader)) == "" &&
		r.Header.Get(assistantwire.PersonHeader) == "1"
}

// decisionOrigin sets row's source and provenance from who asks: a device's source is manual (the default) or outcome;
// an extension's is outcome only, its machine "extension:<id>", and with a ref its message "ext:<id>:<ref>" (the key
// that keeps a replay from writing twice). An extension may not supersede.
func decisionOrigin(r *http.Request, row *db.TodoDecisionRow, source, ref string) error {
	ext := strings.TrimSpace(r.Header.Get(ExtensionHeader))
	if r.Header.Get(RoleHeader) == roleExtension {
		if ext == "" {
			return errors.New("extension unknown")
		}
	} else if ext != "" {
		return errors.New("extension identity requires extension role")
	}
	switch {
	case source == "" && ext != "", source == db.DecisionOutcome:
		row.Source = db.DecisionOutcome
	case source == "" || source == db.DecisionManual:
		if ext != "" {
			return errors.New("an extension writes outcomes only")
		}
	default:
		return errors.New("source must be manual or outcome")
	}
	if ext == "" {
		if ref != "" {
			return errors.New("ref is an extension's")
		}
		return nil
	}
	if row.SupersedesID != "" {
		return errors.New("an extension cannot supersede a decision")
	}
	if strings.Contains(ref, "#") || utf8.RuneCountInString(ref) > decisionRefMax {
		return fmt.Errorf("ref must be at most %d characters without '#'", decisionRefMax)
	}
	row.SourceMachine = "extension:" + ext
	if ref != "" {
		row.SourceMessage = "ext:" + ext + ":" + ref
	}
	return nil
}

// decisionNow is now as Postgres keeps it (microseconds), so the order checks compare what was stored.
func decisionNow() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }

// decisionText is a decision's text as kept: trimmed, at most decisionTextMax runes.
func decisionText(s string) string { return clip(strings.TrimSpace(s), decisionTextMax) }

// bindInteractionTodo fixes an interaction to the todo its agent owns at creation, or restores its recorded binding.
func (s *Service) bindInteractionTodo(ctx context.Context, ix proto.Interaction) proto.Interaction {
	recorder, _ := s.store().(interactionRecorder)
	return askround.BindInteraction(ctx, recorder, ix, historyTimeout, func(ctx context.Context) (wireids.TodoID, error) {
		if err := s.ensureTodosLoaded(ctx); err != nil {
			return "", err
		}
		s.todos.mu.RLock()
		defer s.todos.mu.RUnlock()
		return wireids.TodoID(s.todos.activeBySession[[2]string{ix.MachineID, ix.SessionID}]), nil
	}, s.logf)
}

// cardDecisions: the user answered a question card (interaction.resolved); when its agent works on a todo, each
// answered question is a decision of that todo. Only Claude Code's option questions (AskUserQuestion) count: approvals
// and permissions are not decisions about the work, and a dismissed or failed card answered nothing.
func (s *Service) cardDecisions(ctx context.Context, ix proto.Interaction, r proto.Resolution, status string) {
	if err := s.ledgerCardDecisions(ctx, ix, r, status); err != nil {
		s.logf("entries: card answer could not be recorded: %v", err)
	}
	s.recordCardTodoDecisions(ctx, ix, r, status)
}

// recordCardTodoDecisions writes todo decision rows and ends the task-bound owner wait. status is the card resolution
// status: only "resolved" records decisions, so failed/expired answers cannot write a grant. The Action path passes
// "resolved" itself; the ledger there is recorded strictly, so this half stays separate.
func (s *Service) recordCardTodoDecisions(ctx context.Context, ix proto.Interaction, r proto.Resolution, status string) {
	// End the bound owner wait and wake the supervisor first: this must not depend on the decision-row eligibility
	// or on a configured decision store.
	if todoID := string(ix.TodoID); todoID != "" && s.clearAskUserOwnerWait(ctx, ix, r) {
		s.signal(superviseSignal{Todo: todoID, Kind: sigOwnerWords, Key: ownerwait.CardAnswerWakeKey(ix.ID),
			Detail: "The owner answered the task's ask_user card."})
	}
	var last time.Time
	defer func() { s.observeRecoveryCard(ctx, ix, status, r, last) }()
	todo, ok := askround.DecisionTodo(ix, r, status)
	if !ok {
		return
	}
	todoID := string(todo)
	st := s.todoDB()
	if st == nil {
		return
	}
	writeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := s.ensureTodosLoaded(writeCtx); err != nil {
		s.logf("decisions: card %s: todos not loaded: %v", ix.ID, err)
		return
	}
	at := decisionNow()
	insertCtx := s.cardThreadCtx(writeCtx, todoID, ix)
	for i, a := range proto.QuestionAnswers(ix, r) {
		q, c := decisionText(a.Question), decisionText(a.Answer)
		if q == "" || c == "" {
			continue
		}
		at := at.Add(time.Duration(i) * time.Microsecond) // microsecond apart, card order
		row := db.TodoDecisionRow{ID: "dec_" + randomHex(8), TodoID: todoID,
			Question: q, Choice: c, Source: db.DecisionCard, SourceMachine: ix.MachineID, SourceSession: ix.SessionID,
			SourceMessage: ix.ID, CreatedAt: at}
		// A selected grants_execute option gets the strict-gate round provenance; plain options keep ix.ID. The
		// component derives the deterministic stamp the two answer paths share; continuationDecision still gates.
		if _, ok := ownerwait.GrantOption(ix, a.Question, a.Answer); ok {
			row.GrantsExecute = true
			row.SourceMessage = ownerwait.DecisionSourceMessage(ix.CreatedAt, at)
		}
		ok, err := s.insertDecision(insertCtx, st, row)
		if err != nil {
			s.logf("decisions: todo %s, card %s: %v", todoID, ix.ID, err)
			return
		}
		if ok {
			last = at
		}
	}
	if !last.IsZero() {
		s.decisionsChanged(writeCtx, todoID, last)
	}
}

// agentDecisionTool runs todo_decisions / todo_decision_add / todo_visual for agent machine/session (#5279, #23675).
// The todo is the agent's own (activeBySession), never one it names: it cannot read or write another todo.
func (s *Service) agentDecisionTool(ctx context.Context, machine, session, name string, args json.RawMessage, now time.Time) (string, error) {
	if session == "" { // an older node names no session for these tools
		return "", errors.New("Persona could not tell which agent session is calling (the node on this machine may be older than the hub)")
	}
	st := s.todoDB()
	if st == nil {
		return "", errNoDecisionStore
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return "", errTodosUnavailable
	}
	t, ok := s.openTodoOfAgent(machine, session)
	if name == "todo_visual" {
		return visual.AgentTool(ctx, st, t, ok, machine, session, args, now)
	}
	if !ok {
		return "You are not working on an open todo: there are no decisions to read or note.", nil
	}
	if name == "todo_decisions" {
		snapshot, err := visual.ReadDecisionSnapshot(ctx, st, t.ID)
		if err != nil {
			return "", err
		}
		doneAt := t.DoneAt
		if snapshot.Todo() != nil {
			t.Title, doneAt = snapshot.Todo().Title, snapshot.Todo().DoneAt
		}
		if snapshot.Title() != "" {
			t.Title = snapshot.Title()
		}
		todoView := any(map[string]string{"id": t.ID, "title": t.Title})
		if snapshot.Todo() != nil {
			todoView = db.NewTodoMaterialView(snapshot.Todo())
		}
		response := map[string]any{
			"todo":              todoView,
			"decisions":         visual.DecisionViews(doneAt, snapshot.Decisions()),
			"blockers":          visual.BlockerViews(snapshot.Blockers()),
			"observations":      snapshot.Observations(),
			"material_revision": snapshot.Revision(),
		}
		if len(snapshot.Decisions()) == 0 {
			response["message"] = fmt.Sprintf("Todo %s (%q) has no decisions yet.", t.ID, t.Title)
		}
		b, _ := json.Marshal(response)
		return string(b), nil
	}
	var a struct {
		Question     string `json:"question"`
		Choice       string `json:"choice"`
		Reason       string `json:"reason"`
		SupersedesID string `json:"supersedes_id"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("arguments: %v", err)
	}
	row := db.TodoDecisionRow{ID: "dec_" + randomHex(8), TodoID: t.ID, Question: decisionText(a.Question),
		Choice: decisionText(a.Choice), Reason: decisionText(a.Reason), Source: db.DecisionAgent, SourceMachine: machine,
		SourceSession: session, SupersedesID: strings.TrimSpace(a.SupersedesID), CreatedAt: now.UTC().Truncate(time.Microsecond)}
	if row.Question == "" || row.Choice == "" {
		return "", errors.New("question and choice cannot be empty")
	}
	if row.SupersedesID != "" {
		// The user's calls are theirs to change: an agent replacing one would drop it from what every later agent reads.
		all, err := st.ListTodoDecisions(ctx, t.ID, true)
		if err != nil {
			return "", err
		}
		i := slices.IndexFunc(all, func(d db.TodoDecisionRow) bool { return d.ID == row.SupersedesID })
		if i < 0 {
			return "", errors.New("supersedes_id must be an earlier decision of this todo (see todo_decisions)")
		}
		if src := all[i].Source; src != db.DecisionAgent && src != db.DecisionOutcome {
			return "", errors.New("that decision is the user's: ask them instead of replacing it")
		}
	}
	if !s.noteRate.Allow(machine, session, now, reportLimit, reportWindow) {
		return "", fmt.Errorf("too many decisions: at most %d in %d minutes; note only the calls that change the work",
			reportLimit, int(reportWindow.Minutes()))
	}
	if _, err := s.insertDecision(ctx, st, row); err != nil {
		if errors.Is(err, db.ErrDecisionSupersede) {
			return "", errors.New("supersedes_id must be an earlier decision of this todo (see todo_decisions)")
		}
		return "", err
	}
	s.decisionsChanged(ctx, t.ID, row.CreatedAt)
	s.logf("todo %s: %s noted decision %s", t.ID, short(session), row.ID)
	return fmt.Sprintf("Noted on todo %s as decision %s (yours, not the user's: it shows as noted by an agent).", t.ID, row.ID), nil
}

// agentDecisionView is a decision as todo_decisions gives it to an agent: who made the call, in words.
type agentDecisionView = assistantwire.TodoAgentDecisionView

// decisionsChanged: the store bumped the todo's updated_at with its decisions; the kept todo follows, and the apps
// refetch (they reload a todo's decisions when its updated_at moves).
func (s *Service) decisionsChanged(ctx context.Context, todoID string, at time.Time) {
	s.todos.mu.Lock()
	if t, ok := s.todos.todos[todoID]; ok && at.After(t.UpdatedAt) {
		t.UpdatedAt = at
	}
	s.todos.mu.Unlock()
	s.todosChanged(ctx)
}

// todoDecisionsContext is the context block of one todo's decisions in effect, for supervision and card delegation;
// empty when it has none or they cannot be read.
func (s *Service) todoDecisionsContext(ctx context.Context, todoID string) string {
	return s.renderTodoDecisionsContext(ctx, todoID, []string{todoID})
}

// todoHandoffDecisionsContext also carries the decisions of the todo's actual continuation ancestors. Their records
// stay historical context: no decision supersedes one on another todo, and none creates an authorization.
func (s *Service) todoHandoffDecisionsContext(ctx context.Context, todoID string) string {
	return s.renderTodoDecisionsContext(ctx, todoID, s.continuationTodos(todoID))
}

// renderTodoDecisionsContext renders the effective decisions of ids (oldest first), globally in time order. A read
// failure omits only that todo's decisions and is logged; the handoff still goes on with the rest.
func (s *Service) renderTodoDecisionsContext(ctx context.Context, todoID string, ids []string) string {
	st := s.todoDB()
	if st == nil || todoID == "" {
		return ""
	}
	var list []db.TodoDecisionRow
	for _, id := range ids {
		rows, err := st.ListTodoDecisions(ctx, id, false)
		if err != nil {
			s.logf("decisions: todo %s: %v", id, err)
			continue
		}
		list = append(list, rows...)
	}
	if len(list) == 0 {
		return ""
	}
	slices.SortFunc(list, func(a, b db.TodoDecisionRow) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	todos := map[string]Todo{}
	agents := map[[2]string]string{}
	for _, id := range ids {
		if t, ok := s.todoNow(id); ok {
			todos[id] = t
			for _, a := range t.Agents {
				agents[[2]string{a.MachineID, a.SessionID}] = a.Title
			}
		}
	}
	loc := s.location(ctx)
	d := prompts.TodoDecisions{Language: answerLanguage(s.hello(ctx).Locale), Title: contextText(todos[todoID].Title)}
	for i, r := range list {
		var source, asker, ancestor string
		switch r.Source {
		case db.DecisionOutcome: // todo_outcome.go: pulled out of a reply, the user did not make it
			source = prompts.TodoDecisionOutcome
			if todo, ok := todos[r.TodoID]; ok {
				if _, earlier := earlierPhase(todo, r); earlier {
					source = prompts.TodoDecisionEarlierOutcome
				}
			}
		case db.DecisionAgent: // todo_decision_add, the agent's own call
			source = prompts.TodoDecisionAgent
		case db.DecisionThread:
			source = prompts.TodoDecisionThread
		case db.DecisionCard:
			source = prompts.TodoDecisionCard
			asker = contextText(oneLine(strings.TrimSpace(agents[[2]string{r.SourceMachine, r.SourceSession}])))
		}
		if r.TodoID != todoID {
			ancestor = strings.TrimSpace(todos[r.TodoID].Title)
			if ancestor == "" {
				ancestor = r.TodoID
			}
			ancestor = contextText(oneLine(ancestor))
		}
		d.Decisions = append(d.Decisions, prompts.TodoDecision{N: i + 1, Question: contextText(r.Question),
			Choice: contextText(r.Choice), Reason: contextText(r.Reason), When: r.CreatedAt.In(loc).Format("01-02 15:04"),
			Source: source, Asker: asker, Ancestor: ancestor})
	}
	return prompts.RenderTodoDecisions(d)
}

// contextText keeps a text from closing the context block it is put in (prompts.ContextBody), and indents its later lines under the item, so a text cannot pass for a
// decision of its own (a "\n2. Chose: …" line).
func contextText(s string) string {
	return strings.ReplaceAll(strings.TrimSpace(prompts.ContextBody(s)), "\n", "\n      ")
}

// withTodoDecisions puts the todo's and its continuation ancestors' decisions before text handed to an agent;
// text as it is without any.
func (s *Service) withTodoDecisions(ctx context.Context, todoID, text string) string {
	return s.withTodoDecisionsForAgent(ctx, todoID, "", text)
}

// withTodoDecisionsForAgent is withTodoDecisions for a known agent kind. An agy workflow
// command keeps its body at byte 0 and receives the decisions after it.
func (s *Service) withTodoDecisionsForAgent(ctx context.Context, todoID, agent, text string) string {
	if strings.TrimSpace(text) == "" {
		return text
	}
	if c := s.todoHandoffDecisionsContext(ctx, todoID); c != "" {
		return agentprompt.WithContext(agent, text, c)
	}
	return text
}

// Permission and plan cards carry a session instead of a question binding.
// A newer assignment must never inherit an older card.
func (s *Service) observeRecoveryCard(ctx context.Context, ix proto.Interaction, status string, r proto.Resolution, last time.Time) {
	if ix.TodoID == "" && (ix.Kind == proto.IxPermission || ix.Kind == proto.IxPlan || ix.Kind == proto.IxElicitation) {
		if t, ok := s.taskOf(ctx, ix.MachineID, ix.SessionID); ok {
			if at := taskRepositoryAgentLinkedAt(t, ix.MachineID, ix.SessionID); !at.IsZero() && !at.After(ix.CreatedAt) {
				ix.TodoID = wireids.TodoID(t.ID)
			}
		}
	}
	s.autopull.ObserveCardAfter(ix, status, r, last)
}
