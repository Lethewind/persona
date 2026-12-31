package assistant

import "testing"

type codexVisitorFlags struct {
	listed                     bool
	state, direct, provisional flagView
}

func (f codexVisitorFlags) stateFlagView(string) (flagView, bool) {
	return f.state, f.state != (flagView{})
}

func (f codexVisitorFlags) procFlagView(id string) (flagView, flagView, bool, bool, bool) {
	empty := flagView{}
	return f.direct, f.provisional, f.direct != empty, f.provisional != empty, f.listed && id == "reserved"
}

func TestCodexVisitorPrebindingOnlyIdentifiesVisitor(t *testing.T) {
	visitor := newFlagView(true, false)
	router := newFlagView(false, true)
	for _, tc := range []struct {
		name                    string
		flags                   codexVisitorFlags
		wantVisitor, wantRouter bool
	}{
		{"prebound", codexVisitorFlags{listed: true}, true, false},
		{"bound visitor", codexVisitorFlags{listed: true, state: visitor}, true, false},
		{"owner", codexVisitorFlags{}, false, false},
		{"stored visitor", codexVisitorFlags{state: visitor}, true, false},
		{"active visitor", codexVisitorFlags{direct: visitor}, true, false},
		{"provisional visitor", codexVisitorFlags{provisional: visitor}, true, false},
		{"stored router", codexVisitorFlags{state: router}, false, true},
		{"active router", codexVisitorFlags{direct: router}, false, true},
		{"provisional router", codexVisitorFlags{provisional: router}, false, true},
		{"explicit router with visitor id", codexVisitorFlags{listed: true, provisional: router}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, id := range []string{"reserved", "reserved/child"} {
				v := sessionFlag(tc.flags, "/", id, true)
				r := sessionFlag(tc.flags, "/", id, false)
				if v != tc.wantVisitor || r != tc.wantRouter {
					t.Errorf("%q visitor=%v router=%v, want visitor=%v router=%v", id, v, r, tc.wantVisitor, tc.wantRouter)
				}
			}
		})
	}
}
