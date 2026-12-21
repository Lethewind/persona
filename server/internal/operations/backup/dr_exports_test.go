package backup

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestWithDatabaseStripsQueryParams(t *testing.T) {
	cases := []string{
		"postgres://user:pass@127.0.0.1:5432/live_hub?dbname=live_hub&sslmode=disable",
		"postgresql://user:pass@127.0.0.1:5432/live_hub?database=live_hub&DBNAME=override",
		"postgres://user:pass@127.0.0.1:5432/?dbname=live_hub",
	}
	for _, raw := range cases {
		got, err := WithDatabase(raw, "persona_dr_staged_h_abc")
		if err != nil {
			fatalf(t, "WithDatabase(%q): %v", raw, err)
		}
		cfg, err := pgx.ParseConfig(got)
		if err != nil {
			fatalf(t, "pgx.ParseConfig(%q): %v", got, err)
		}
		if cfg.Database != "persona_dr_staged_h_abc" {
			fatalf(t, "WithDatabase(%q) -> %q parsed database=%q, want persona_dr_staged_h_abc", raw, got, cfg.Database)
		}
		if strings.Contains(strings.ToLower(got), "dbname=") || strings.Contains(strings.ToLower(got), "database=") {
			fatalf(t, "WithDatabase(%q) left query db param in %q", raw, got)
		}
	}
}

type singleDBFaultBackend struct {
	postgresBackend
	exists   map[string]bool
	failMove func(from, to string) error
}

func (b *singleDBFaultBackend) Exists(_ context.Context, _ Target, name string) (bool, error) {
	return b.exists[name], nil
}

func (b *singleDBFaultBackend) Rename(_ context.Context, _ Target, from, to string) error {
	if b.failMove != nil {
		if err := b.failMove(from, to); err != nil {
			return err
		}
	}
	delete(b.exists, from)
	b.exists[to] = true
	return nil
}

func (b *singleDBFaultBackend) Drop(_ context.Context, _ Target, name string) error {
	delete(b.exists, name)
	return nil
}

func TestSingleDBSwapRollbackDoesNotPanic(t *testing.T) {
	hubT := Target{Part: "hub", Database: "live_hub", URL: "postgres://127.0.0.1:5432/live_hub"}

	// Case 1: Clean rollback after staged->target rename fails.
	fb := &singleDBFaultBackend{
		exists: map[string]bool{"live_hub": true, "staged_hub": true},
		failMove: func(from, to string) error {
			if from == "staged_hub" && to == "live_hub" {
				return errors.New("injected install failure")
			}
			return nil
		},
	}
	op := NewOperator()
	op.backend = fb
	notInstalled := knowing(func(l layout) bool { return l.bundle == atStage && l.original != atAside })
	part := &swapPart{target: hubT, label: "hub", role: "h", stage: "staged_hub", known: notInstalled}
	iErr := op.install(t.Context(), part)
	if iErr == nil {
		fatal(t, "expected install error")
	}
	outcome, rErr := op.rollBack([]*swapPart{part}, iErr)
	if rErr == nil || !strings.Contains(rErr.Error(), "injected install failure") {
		fatalf(t, "unexpected rollback err: %v", rErr)
	}
	if !fb.exists["live_hub"] || fb.exists["staged_hub"] || outcome[0].parked != "" {
		fatalf(t, "single-DB rollback did not restore live_hub and drop stage: exists=%v outcome=%+v", fb.exists, outcome)
	}

	// Case 2: Rollback itself fails (produces *swapError) — Error() must format cleanly without manager label.
	fb2 := &singleDBFaultBackend{
		exists: map[string]bool{"live_hub": true, "staged_hub": true},
		failMove: func(from, to string) error {
			if from == "staged_hub" && to == "live_hub" {
				return errors.New("injected install failure")
			}
			if strings.HasPrefix(from, "persona_previous_h_") && to == "live_hub" {
				return errors.New("injected restore failure")
			}
			return nil
		},
	}
	op2 := NewOperator()
	op2.backend = fb2
	part2 := &swapPart{target: hubT, label: "hub", role: "h", stage: "staged_hub", known: notInstalled}
	iErr2 := op2.install(t.Context(), part2)
	_, rErr2 := op2.rollBack([]*swapPart{part2}, iErr2)
	var se *swapError
	if !errors.As(rErr2, &se) {
		fatalf(t, "expected *swapError, got %T (%v)", rErr2, rErr2)
	}
	msg := se.Error()
	if !strings.Contains(msg, "Previous hub database:") || strings.Contains(msg, "previous built-in manager database:") {
		fatalf(t, "single-DB swapError formatted unexpectedly: %s", msg)
	}
}
