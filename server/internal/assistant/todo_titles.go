package assistant

import (
	"context"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/titleguard"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
)

// A todo a task opens (task_plan, agent_start) used to be titled with its prompt's first line, which opens with what
// the agent is told rather than what the work is: "ultrathink ultracode, the owner's feedback of 11-05 19:47, cleared to start: …" (in Chinese)
// (#2775, docs/assistant/todos.md "To-do titles"). The todo now gets that line cleaned up at once (titleguard.CleanTodo), so nothing
// waits; the small-task model then names it from the prompt in the background, and its title replaces the cleaned
// one only while the todo still has it: a title the user gave meanwhile stays.

var (
	todoTitleMax   = titleguard.MaxTodo
	cleanTodoTitle = titleguard.CleanTodo
	cutTitle       = titleguard.Cut
)

// taskTitle is the title a todo for a task with this prompt starts with: given, the assistant's own (task_plan),
// stays when it is a real title; one that is the prompt's opening, too long or opens with what cleanTodoTitle takes
// off is cleaned. retitle: the model should name it (it was not the assistant's good title).
func (s *Service) taskTitle(ctx context.Context, given, prompt string) (title string, retitle bool) {
	max := todoTitleMax(s.hello(ctx).Locale)
	given = strings.TrimSpace(given)
	if given != "" && !titleguard.PromptLike(given, max) {
		return given, false
	}
	if title = cleanTodoTitle(given, max); title == "" || given == "" {
		title = cleanTodoTitle(prompt, max)
	}
	if title == "" {
		title = cutRunes(oneLine(given+" "+prompt), max)
	}
	return title, true
}

// nameTodoLater has the model name a task's todo, off the caller's path; from is the title it was made with.
func (s *Service) nameTodoLater(ctx context.Context, id, from, prompt string) {
	s.todos.titling.Add(1)
	go func() {
		defer s.todos.titling.Done()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		to := s.todoTitleWithin(ctx, prompt, func(ctx context.Context) (*ai.Client, time.Time, error) {
			// The budget runs from the start of resolution. Resolution keeps the API budget (15 s) as before; only
			// a title that resolved to a launcher gets the longer deadline, counted from the same start.
			start := time.Now()
			rctx, cancel := context.WithTimeout(ctx, todoTitleTimeout)
			defer cancel()
			model, timeout, err := s.laterTodoTitleModel(rctx)
			return model, start.Add(timeout), err
		})
		if to == "" || to == from {
			return
		}
		if _, ok, err := s.retitleTodo(ctx, id, from, to); err != nil {
			s.logf("todo %s: title: %v", id, err)
		} else if ok {
			s.logf("todo %s: titled %q", id, to)
		}
	}()
}

// How long the model may take for a to-do's title: todoTitleTimeout where a caller waits (the retitle route) and on
// an API connection; todoTitleLauncherTimeout in the background (nameTodoLater) on a launcher, where a request can
// start the CLI first (agy runs that answered took 12 to 48 s in #13443's logs). It stays inside nameTodoLater's
// minute.
const (
	todoTitleTimeout         = 15 * time.Second
	todoTitleLauncherTimeout = 50 * time.Second
)

// laterTodoTitleModel is the to-do title's model and budget in the background, from one resolution of todo.title: the
// budget is chosen by the configuration the call then runs on (longer on a launcher), so a settings change in between
// cannot give a launcher the API budget. A resolution error is returned as is (the todo keeps its title); it is not
// retried through a second lookup.
func (s *Service) laterTodoTitleModel(ctx context.Context) (*ai.Client, time.Duration, error) {
	client, c, err := s.models().ResolvePurposeClient(ctx, "todo.title", "")
	if err != nil {
		return nil, 0, err
	}
	timeout := todoTitleTimeout
	if c.RunLauncher != "" {
		timeout = todoTitleLauncherTimeout
	}
	return client, timeout, nil
}

// todoTitleFromModel is todoTitleWithin with the budget of a caller that waits (resolution happens inside it).
func (s *Service) todoTitleFromModel(ctx context.Context, prompt string) string {
	return s.todoTitleWithin(ctx, prompt, func(context.Context) (*ai.Client, time.Time, error) {
		return s.models().PurposeModel("todo.title"), time.Now().Add(todoTitleTimeout), nil
	})
}

// todoTitleWithin is the small-task model's title for a task with this prompt; "" when there is no model, it fails or
// says nothing usable (the todo keeps the title it has). pick gives the model and the call's deadline; it runs after
// the prompt and locale are ready, so the model's budget starts there on both paths.
func (s *Service) todoTitleWithin(ctx context.Context, prompt string, pick func(context.Context) (*ai.Client, time.Time, error)) string {
	prompt = strings.TrimSpace(contextBlock.ReplaceAllString(prompt, ""))
	if prompt == "" {
		return ""
	}
	locale := s.hello(ctx).Locale
	max := todoTitleMax(locale)
	language := answerLanguage(locale)
	model, deadline, err := pick(ctx)
	if err != nil {
		if !ai.IsPaused(err) {
			s.logf("todo title: %v", err)
		}
		return ""
	}
	cctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	// Reasoning models think first: a small max_tokens comes back empty (agents_start.go's tab names). Thinking is
	// switched off for this short naming call, and a cut-off chain-of-thought line is dropped before it can replace
	// the title (title_guard.go).
	r, err := model.Chat(cctx, ai.Request{
		System:          prompts.RenderTodoTitle(prompts.TodoTitle{Language: language, Max: max}),
		Messages:        []ai.Message{{Role: ai.RoleUser, Content: prompts.RenderTodoTitleInput(cutRunes(prompt, 1500), language)}},
		MaxTokens:       200,
		DisableThinking: true,
	})
	if err != nil {
		if !ai.IsPaused(err) {
			s.logf("todo title: %v", err)
		}
		return ""
	}
	text := stripTitleThinking(r.Text)
	if titleReplyIsThinkingLeak(text) {
		s.logf("todo title: dropped thinking leakage %q", clip(oneLine(r.Text), 80))
		return ""
	}
	line := firstTitleLine(text)
	line = strings.Trim(line, "「」『』《》\"'“”`* ")
	return cleanTodoTitle(line, max)
}

// retitleTodo gives todo id the title to while its title is still from; false (no error) when it is not any more or
// the todo is gone.
func (s *Service) retitleTodo(ctx context.Context, id, from, to string) (Todo, bool, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return Todo{}, false, err
	}
	if err := s.todos.warm(ctx, id); err != nil {
		return Todo{}, false, err
	}
	still := func(t *Todo) bool { return t.Title == from }
	s.todos.writing.Lock() // memory takes the rows in the order the store committed them (todoBook.writing)
	now := time.Now().UTC()
	var row db.TodoRow
	if st := s.todoDB(); st != nil {
		r, ok, err := st.RetitleTodo(ctx, id, from, to, now)
		if err != nil || !ok {
			s.todos.writing.Unlock()
			return Todo{}, false, err
		}
		row = *r
	} else {
		cur, ok := s.todoNow(id)
		if !ok || cur.Title != from {
			s.todos.writing.Unlock()
			return Todo{}, false, nil
		}
		row = db.TodoRow{ID: cur.ID, Title: to, Notes: cur.Notes, DoneAt: cur.DoneAt, CreatedAt: cur.CreatedAt, UpdatedAt: now,
			Origin: cur.Origin, PlanID: cur.PlanID, StartError: cur.StartError, DoneBy: cur.DoneBy, DoneReason: cur.DoneReason,
			ReopenedAt: cur.ReopenedAt, Quiet: cur.Quiet, ExternalRun: cloneExternalRun(cur.ExternalRun)}
		cur.KeepPlan(&row)
		row.StateRevision++
	}
	t, doneKeys, ok := s.setTodoRow(id, row, still)
	s.todos.writing.Unlock()
	if ok {
		s.categoryAfterTodoWrite(ctx, id)
		s.todoRowSet(ctx, doneKeys)
	}
	return t, ok, nil
}

func (s *Service) retitleTodos(ctx context.Context, dryRun bool) (assistantwire.WorkspaceRetitleResult, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return assistantwire.WorkspaceRetitleResult{}, errTodosUnavailable
	}
	max := todoTitleMax(s.hello(ctx).Locale)
	todo, err := s.todos.read(ctx, nil, func(t *Todo) bool { return t.Origin != "" })
	if err != nil {
		return assistantwire.WorkspaceRetitleResult{}, err
	}
	todo = slices.DeleteFunc(todo, func(t Todo) bool { return !titleguard.Retitleable(t.Title, t.Notes, max) })
	sort.Slice(todo, func(i, j int) bool { return todo[i].CreatedAt.After(todo[j].CreatedAt) })

	// The model, a few at a time, with the cleaned title as a fallback.
	names := make([]string, len(todo))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, t := range todo {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			if names[i] = s.todoTitleFromModel(ctx, t.Notes); names[i] == "" {
				names[i] = cleanTodoTitle(t.Notes, max)
			}
		})
	}
	wg.Wait()

	out := assistantwire.WorkspaceRetitleResult{DryRun: dryRun, Todos: make([]assistantwire.WorkspaceRetitledTask, 0, len(todo))}
	for i, t := range todo {
		if names[i] == "" || names[i] == t.Title {
			continue
		}
		if !dryRun {
			_, ok, err := s.retitleTodo(ctx, t.ID, t.Title, names[i])
			if err != nil {
				return assistantwire.WorkspaceRetitleResult{}, err
			}
			if !ok { // renamed or deleted meanwhile
				continue
			}
		}
		out.Todos = append(out.Todos, assistantwire.WorkspaceRetitledTask{
			ID: assistantwire.TaskID(t.ID), OldTitle: assistantwire.TaskTitle(t.Title), NewTitle: assistantwire.TaskTitle(names[i]),
		})
	}
	return out, nil
}
