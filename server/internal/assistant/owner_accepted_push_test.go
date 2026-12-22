package assistant

import (
	"testing"
	"time"
)

func TestOwnerAcceptedPush(t *testing.T) {
	owner := func(text string) *BriefRequest { return &BriefRequest{Text: text, At: time.Now().UTC()} }
	for _, tc := range []struct {
		name, by        string
		req             *BriefRequest
		userCheck, held bool
		want            int
	}{
		{"owner asked", briefByOwner, owner("Fix the login crash"), false, false, 1},
		{"held", briefByOwner, owner("Fix the login crash"), false, true, 1},
		{"outside supervision", briefByOwner, owner("<外部督办> 请汇报进度"), false, false, 0},
		{"assistant started", briefByAssistant, nil, false, false, 0},
		{"user check", briefByOwner, owner("Fix the login crash"), true, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo, _, _ := conclusionService(t, true)
			pushQuietFor(t, s, false)
			f.mu.Lock()
			f.notifyResult = NotifyResult{OK: true, Held: tc.held}
			f.mu.Unlock()
			s.tbriefs.mu.Lock()
			tb := s.tbriefs.briefs[s.tbriefs.links[todo.ID].Brief]
			tb.rec.StartedBy, tb.rec.Request = tc.by, tc.req
			s.tbriefs.mu.Unlock()
			reviewTask(t, s, todo.ID, map[string]any{"verdict": "accepted", "note": "Merged\nDetails", "user_check": tc.userCheck})
			count := 0
			for _, n := range f.pushed() {
				if n.Title == todo.Title {
					count++
					if n.Asked || n.RelatedKey != "owner-accepted:"+todo.ID || n.Body != "Merged" || n.SessionID != "conv1" {
						t.Fatalf("unexpected push: %+v", n)
					}
				}
			}
			if count != tc.want {
				t.Fatalf("acceptance pushes = %d, want %d", count, tc.want)
			}
			if a := askOf(s, todo.ID); tc.held && (a == nil || !a.Conclusion || !a.NoCard) {
				t.Fatalf("held conclusion must be cardless: %+v", a)
			}
		})
	}
}
