package decisionbrief

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCheckRequiresAllThree(t *testing.T) {
	complete := []string{"none previously discussed", "the release scope changed", "Ship the smaller patch"}
	if err := Check(complete[0], complete[1], complete[2]); err != nil {
		t.Fatalf("complete brief rejected: %v", err)
	}
	for _, prior := range []string{"none", "  "} {
		if prior == "  " {
			if err := Check(prior, complete[1], complete[2]); err == nil || !strings.Contains(err.Error(), "prior_decision") {
				t.Fatalf("blank prior decision: %v", err)
			}
		} else if err := Check(prior, complete[1], complete[2]); err != nil {
			t.Fatalf("explicit no prior decision rejected: %v", err)
		}
	}
	cases := []struct {
		name, prior, changed, recommend, want string
	}{
		{"prior missing", "", complete[1], complete[2], "prior_decision"},
		{"prior whitespace", "\n\t ", complete[1], complete[2], "prior_decision"},
		{"context missing", complete[0], "", complete[2], "new_context"},
		{"context whitespace", complete[0], "   ", complete[2], "new_context"},
		{"recommend missing", complete[0], complete[1], "", "recommend"},
		{"recommend whitespace", complete[0], complete[1], " \n ", "recommend"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := Check(tc.prior, tc.changed, tc.recommend)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to name %s", err, tc.want)
			}
			if !strings.Contains(err.Error(), "Supply every listed field") {
				t.Fatalf("error does not tell the caller how to retry: %v", err)
			}
		})
	}
	err := Check("", "", "")
	for _, field := range []string{"prior_decision", "new_context", "recommend"} {
		if err == nil || !strings.Contains(err.Error(), field) {
			t.Fatalf("all-missing error = %v, want %s", err, field)
		}
	}
	if !strings.Contains(err.Error(), `"none"`) {
		t.Fatalf("error does not explain the explicit-none option: %v", err)
	}
}

func TestCheckQuestionsNamesTheQuestion(t *testing.T) {
	err := CheckQuestions("none", "scope changed", []string{"Yes", " "})
	if err == nil || !strings.Contains(err.Error(), "questions[1].recommend") {
		t.Fatalf("error = %v, want questions[1].recommend", err)
	}
	if err := CheckQuestions("none", "scope changed", []string{"Yes", "No"}); err != nil {
		t.Fatal(err)
	}
}

func TestCheckAskUserExemptionsAndRawFields(t *testing.T) {
	complete := []byte(`{"prior_decision":"none","new_context":"new facts","questions":[{"question":"Proceed?","recommend":"Yes"}]}`)
	if err := CheckAskUser(complete, "owner", ""); err != nil {
		t.Fatalf("complete owner ask rejected: %v", err)
	}
	for _, raw := range [][]byte{
		[]byte(`{"new_context":"new facts","questions":[{"question":"Proceed?","recommend":"Yes"}]}`),
		[]byte(`{"prior_decision":"none","questions":[{"question":"Proceed?","recommend":"Yes"}]}`),
		[]byte(`{"prior_decision":"none","new_context":"new facts","questions":[{}]}`),
		[]byte(`{"prior_decision":"  ","new_context":"\n","questions":[{"question":"Proceed?","recommend":""}]}`),
	} {
		if err := CheckAskUser(raw, "owner", ""); err == nil {
			t.Fatalf("incomplete owner ask passed: %s", raw)
		}
	}
	if err := CheckAskUser([]byte(`{}`), "internal", ""); err != nil {
		t.Fatalf("internal ask exempt: %v", err)
	}
	if err := CheckAskUser([]byte(`{}`), "owner", "login"); err != nil {
		t.Fatalf("personal action ask exempt: %v", err)
	}
}

func TestPersonalActionCards(t *testing.T) {
	secret := proto.Interaction{}
	secret.Secret = true
	form := proto.Interaction{}
	form.Fields = make([]proto.Field, 1)
	elicitation := proto.Interaction{}
	elicitation.Kind = proto.IxElicitation
	proposal := proto.Interaction{}
	proposal.OwnerProposal = true
	batch := proto.Interaction{}
	batch.ApprovalBatchID = "batch_1"
	inPerson := proto.Interaction{}
	inPerson.DecisionClass = proto.DecisionInPerson
	money := proto.Interaction{}
	money.DecisionClass = proto.DecisionMoney
	loginAsk := proto.Interaction{}
	loginAsk.ToolName = "ask_user"
	loginAsk.ToolInput = []byte(`{"owner_action":"login"}`)
	ordinary := proto.Interaction{}
	ordinary.Kind = proto.IxQuestion
	irreversible := proto.Interaction{}
	irreversible.DecisionClass = proto.DecisionIrreversible
	for name, ix := range map[string]proto.Interaction{
		"secret": secret, "form": form, "elicitation": elicitation, "proposal": proposal,
		"batch": batch, "in person": inPerson, "money": money, "login ask": loginAsk,
	} {
		if !PersonalAction(ix) {
			t.Errorf("%s card was not exempted", name)
		}
	}
	for name, ix := range map[string]proto.Interaction{"ordinary": ordinary, "irreversible": irreversible} {
		if PersonalAction(ix) {
			t.Errorf("%s decision card was wrongly exempted", name)
		}
	}
}

func TestCheckEscalationUsesTheWholeBatch(t *testing.T) {
	secret := proto.Interaction{}
	secret.Secret = true
	login := proto.Interaction{}
	login.ToolName = "ask_user"
	login.ToolInput = []byte(`{"owner_action":"second_factor"}`)
	if err := CheckEscalation([]proto.Interaction{secret, login}, "", "", ""); err != nil {
		t.Fatalf("personal-action batch exempt: %v", err)
	}
	ordinary := proto.Interaction{}
	ordinary.Kind = proto.IxPermission
	if err := CheckEscalation([]proto.Interaction{secret, ordinary}, "", "", ""); err == nil {
		t.Fatal("a batch with an ordinary decision card required no context")
	}
}

func TestContextRenderingKeepsHistoricalText(t *testing.T) {
	if got := ContextText(i18n.En, "", ""); got != "" {
		t.Fatalf("empty context = %q", got)
	}
	if got := WithContext(i18n.En, "Legacy question", "", ""); got != "Legacy question" {
		t.Fatalf("legacy text changed: %q", got)
	}
	got := WithContext(i18n.En, "Question", "Decided on June 1", "The scope changed")
	for _, want := range []string{"Question", "Earlier decision: Decided on June 1", "What changed: The scope changed"} {
		if !strings.Contains(got, want) {
			t.Fatalf("rendered context %q misses %q", got, want)
		}
	}
	if got := WithContext(i18n.ZhHans, "", "未讨论过", "有新情况"); !strings.Contains(got, "此前决定：未讨论过") || !strings.Contains(got, "新情况：有新情况") {
		t.Fatalf("Chinese context = %q", got)
	}
}

func TestCheckAskUserRejectsARecommendationThatIsNotAnOptionLabel(t *testing.T) {
	raw := []byte(`{"prior_decision":"none","new_context":"new facts","questions":[{"question":"Proceed?","recommend":"Yes, with a canary","options":[{"label":"Yes"},{"label":"No"}]}]}`)
	err := CheckAskUser(raw, "owner", "")
	if err == nil || !strings.Contains(err.Error(), "exact label") {
		t.Fatalf("error = %v, want an exact-label refusal", err)
	}
}

// CheckAskUserFindings returns the grouped missing-field refusal and every non-label recommendation together, so the
// ask_user aggregator can present them in one retry instead of returning one gate at a time.
func TestCheckAskUserFindingsAggregatesMissingAndBadLabels(t *testing.T) {
	raw := []byte(`{"questions":[` +
		`{"recommend":"","options":[{"label":"Yes"}]},` +
		`{"recommend":"Maybe later","options":[{"label":"Yes"},{"label":"No"}]}]}`)
	errs := Policy{}.CheckAskUserFindings(raw, "owner", "")
	if len(errs) != 2 {
		t.Fatalf("findings = %d (%v), want the missing-brief group and the bad label", len(errs), errs)
	}
	joined := errs[0].Error() + "\n" + errs[1].Error()
	for _, want := range []string{"prior_decision", "new_context", "questions[0].recommend", "exact label", "questions[1].recommend"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("aggregated findings missing %q: %s", want, joined)
		}
	}
	// The single-error entry point keeps the original first refusal verbatim.
	if err := CheckAskUser(raw, "owner", ""); err == nil || !strings.Contains(err.Error(), "owner decision is missing required context") {
		t.Fatalf("CheckAskUser = %v, want the grouped missing-context error first", err)
	}
	// Exempt modes report nothing even with empty brief fields.
	if got := (Policy{}).CheckAskUserFindings(raw, "internal", ""); len(got) != 0 {
		t.Fatalf("internal call not exempt: %v", got)
	}
	if got := (Policy{}).CheckAskUserFindings(raw, "owner", "login"); len(got) != 0 {
		t.Fatalf("personal-action call not exempt: %v", got)
	}
}
