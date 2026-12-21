package doctor_test

// Property tests for the diagnostic report aggregation: the fail-closed OK
// predicate, the status histogram the text summary prints, and the stale/missing
// regeneration filter. Oracles are independent small models of the stated
// contracts; the production checks keep their order and text elsewhere.

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/machineops/doctor"
	"pgregory.net/rapid"
)

func drawStatus(t *rapid.T) string {
	return rapid.SampledFrom([]string{doctor.DoctorOK, doctor.DoctorWarn, doctor.DoctorFail}).Draw(t, "status")
}

func TestRapidReportOKIsFailClosed(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(0, 24).Draw(t, "n")
		checks := make([]doctor.Check, n)
		anyFail := false
		for i := range checks {
			status := drawStatus(t)
			checks[i] = doctor.Check{Name: rapid.StringMatching(`[a-z-]{1,12}`).Draw(t, "name"), Status: status}
			if status == doctor.DoctorFail {
				anyFail = true
			}
		}
		if got := doctor.ReportOK(checks); got != !anyFail {
			t.Fatalf("ReportOK = %v for fail=%v checks=%+v", got, anyFail, checks)
		}
		// The empty report is OK: nothing failed.
		if !doctor.ReportOK(nil) {
			t.Fatal("empty report must be OK")
		}
	})
}

func TestRapidCountStatusesMatchesHistogram(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(0, 40).Draw(t, "n")
		checks := make([]doctor.Check, n)
		want := map[string]int{doctor.DoctorOK: 0, doctor.DoctorWarn: 0, doctor.DoctorFail: 0}
		for i := range checks {
			status := drawStatus(t)
			state := rapid.SampledFrom([]string{"", "current", "stale", "missing", "unanswered"}).Draw(t, "state")
			checks[i] = doctor.Check{Status: status, State: state}
			want[status]++
		}
		got := doctor.CountStatuses(checks)
		for _, status := range []string{doctor.DoctorOK, doctor.DoctorWarn, doctor.DoctorFail} {
			if got[status] != want[status] {
				t.Fatalf("count[%s] = %d, want %d (all=%v)", status, got[status], want[status], checks)
			}
		}
		// The histogram totals every check exactly once.
		total := got[doctor.DoctorOK] + got[doctor.DoctorWarn] + got[doctor.DoctorFail]
		if total != n {
			t.Fatalf("histogram total %d != %d", total, n)
		}
	})
}

func TestRapidSeverityOrderingIsTotalAndStable(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		if doctor.SeverityRank(doctor.DoctorFail) <= doctor.SeverityRank(doctor.DoctorWarn) ||
			doctor.SeverityRank(doctor.DoctorWarn) <= doctor.SeverityRank(doctor.DoctorOK) {
			t.Fatal("severity order must be fail > warn > ok")
		}
		if doctor.SeverityRank("mystery") >= doctor.SeverityRank(doctor.DoctorOK) {
			t.Fatal("unknown status must rank below ok")
		}
		n := rapid.IntRange(0, 40).Draw(t, "n")
		type tagged struct {
			idx int
			c   doctor.Check
		}
		checks := make([]tagged, n)
		plain := make([]doctor.Check, n)
		for i := range checks {
			status := drawStatus(t)
			c := doctor.Check{Name: rapid.StringMatching(`c[0-9]{1,3}`).Draw(t, "name"), Status: status}
			checks[i] = tagged{idx: i, c: c}
			plain[i] = c
		}
		sorted := doctor.SortBySeverity(plain)
		if len(sorted) != n {
			t.Fatalf("sort changed length %d -> %d", n, len(sorted))
		}
		for i := 1; i < len(sorted); i++ {
			if doctor.SeverityRank(sorted[i-1].Status) < doctor.SeverityRank(sorted[i].Status) {
				t.Fatalf("not severity-sorted at %d: %+v before %+v", i, sorted[i-1], sorted[i])
			}
		}
		// Independent stable-sort oracle: group by rank, preserving input order.
		rankOf := doctor.SeverityRank
		var want []doctor.Check
		for _, rank := range []int{2, 1, 0, -1} {
			for _, c := range plain {
				if rankOf(c.Status) == rank {
					want = append(want, c)
				}
			}
		}
		if len(sorted) != len(want) {
			t.Fatalf("sort changed length %d -> %d", len(plain), len(sorted))
		}
		for i := range want {
			if sorted[i].Name != want[i].Name || sorted[i].Status != want[i].Status ||
				!slices.Equal(sorted[i].Items, want[i].Items) {
				t.Fatalf("stable rank oracle mismatch at %d: %+v vs %+v", i, sorted[i], want[i])
			}
		}
	})
}

func TestRapidStaleCheckFilterSelectsOnlyRepairableStates(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(0, 30).Draw(t, "n")
		checks := make([]doctor.Check, n)
		var want []string
		for i := range checks {
			name := rapid.StringMatching(`[a-z0-9.-]{1,16}`).Draw(t, "name")
			state := rapid.SampledFrom([]string{"", "current", "stale", "missing", "unanswered"}).Draw(t, "state")
			checks[i] = doctor.Check{Name: name, State: state, Status: drawStatus(t)}
			// Independent oracle: exactly the two repairable generated-file states.
			if state == "stale" || state == "missing" {
				want = append(want, name)
			}
		}
		var got []string
		for _, c := range checks {
			if name, ok := doctor.StaleCheckName(c); ok {
				got = append(got, name)
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("stale names %v, want %v", got, want)
		}
	})
}
