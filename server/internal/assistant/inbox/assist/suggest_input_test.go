package assist

import "testing"

func TestSuggestTodoValidation(t *testing.T) {
	for _, c := range []struct {
		in suggestIn
		ok bool
	}{
		{suggestIn{Kind: "todo", Text: "Send the numbers", Due: "2026-11-15"}, true},
		{suggestIn{Kind: "todo", Text: "Send the numbers", Due: "2026-11-15T18:00:00+08:00"}, true},
		{suggestIn{Kind: "todo", Text: "Send the numbers"}, true},
		{suggestIn{Kind: "todo", Text: "Send the numbers", Due: "Friday"}, false},
		{suggestIn{Kind: "reply", Text: "ok", Due: "2026-11-15"}, false},
		{suggestIn{Kind: "todo", Text: "x", Item: "a"}, true},
	} {
		if err := c.in.Check(); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c.in, err)
		}
	}
}
