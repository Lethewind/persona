package book

import (
	"context"
	"testing"
)

// What is told of a task has the links as they are told, and the task keeps its own.
func TestATaskAsItIsTold(t *testing.T) {
	task := &Todo{ID: "todo_1", Agents: []TodoAgent{{SessionID: "a", Title: "one"}}}
	links := func(_ context.Context, links []TodoAgent) []TodoAgent {
		return []TodoAgent{{SessionID: links[0].SessionID}}
	}
	if told := task.Told(t.Context(), links); told == task || told.ID != "todo_1" || told.Agents[0] != (TodoAgent{SessionID: "a"}) || task.Agents[0].Title != "one" {
		t.Errorf("%+v is told as %+v", task, told)
	}
	if (*Todo)(nil).Told(t.Context(), links) != nil {
		t.Error("no task is told as one")
	}
}
