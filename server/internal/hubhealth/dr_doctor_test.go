package hubhealth

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestReportDoctorDR(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	run := func(body string) (oks, problems, infos, notes []string) {
		get := func(_ context.Context, path string) (*http.Response, error) {
			if path != "/api/v1/admin/cli/dr/status" {
				t.Fatalf("unexpected path %q", path)
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(body)),
			}, nil
		}
		ReportDoctorDR(t.Context(), get, now,
			func(item, detail string) { oks = append(oks, item+": "+detail) },
			func(item, detail string) { problems = append(problems, item+": "+detail) },
			func(item, detail string) { infos = append(infos, item+": "+detail) },
			func(line string) { notes = append(notes, line) },
		)
		return
	}

	// 1. Healthy non-DR installation: ok + note, zero problems.
	oks, problems, infos, notes := run(`{"quarantine":{"active":false},"unresolved_uncertain":0}`)
	if len(oks) != 1 || len(problems) != 0 || len(infos) != 0 || len(notes) != 1 || !strings.Contains(notes[0], "no recorded drill") {
		t.Fatalf("healthy non-DR install: oks=%v problems=%v infos=%v notes=%v", oks, problems, infos, notes)
	}

	// 2. Active dr_promote quarantine with unresolved uncertain items & fresh drill: info (not problem) + fresh note.
	oks, problems, infos, notes = run(`{"quarantine":{"active":true,"cause":"dr_promote","promote_ref":"dr-1"},"unresolved_uncertain":3,"latest_verify_at":"2026-12-19T12:00:00Z","latest_verify_outcome":"ok"}`)
	if len(oks) != 0 || len(problems) != 0 || len(infos) != 1 || !strings.Contains(infos[0], "unresolved_uncertain=3") || !strings.Contains(notes[0], "fresh") {
		t.Fatalf("dr_promote quarantine: oks=%v problems=%v infos=%v notes=%v", oks, problems, infos, notes)
	}

	// 3. Self-fenced stale primary + stale drill (>30d): emits problem + stale note.
	oks, problems, infos, notes = run(`{"quarantine":{"active":true,"cause":"self_fenced","local_term":5,"observed_term":105,"observed_from":"hub-m"},"latest_verify_at":"2026-10-01T00:00:00Z","latest_verify_outcome":"ok"}`)
	if len(problems) != 1 || !strings.Contains(problems[0], "self-fenced") || !strings.Contains(problems[0], "--force-self-fenced") || !strings.Contains(notes[0], "stale") {
		t.Fatalf("self_fenced doctor: oks=%v problems=%v infos=%v notes=%v", oks, problems, infos, notes)
	}

	// 4. Manager quarantine active while hub quarantine inactive: dr_promote emits info, self_fenced emits problem.
	oks, problems, infos, notes = run(`{"quarantine":{"active":false},"manager_quarantine":{"active":true,"cause":"dr_promote","promote_ref":"dr-mgr-1"},"unresolved_uncertain":2}`)
	if len(oks) != 0 || len(problems) != 0 || len(infos) != 1 || !strings.Contains(infos[0], "manager quarantine") {
		t.Fatalf("manager dr_promote doctor: oks=%v problems=%v infos=%v notes=%v", oks, problems, infos, notes)
	}
	oks, problems, infos, notes = run(`{"quarantine":{"active":false},"manager_quarantine":{"active":true,"cause":"self_fenced","promote_ref":"dr-mgr-2"}}`)
	if len(problems) != 1 || !strings.Contains(problems[0], "manager is self-fenced") {
		t.Fatalf("manager self_fenced doctor: oks=%v problems=%v infos=%v notes=%v", oks, problems, infos, notes)
	}
}
