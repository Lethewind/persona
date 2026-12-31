package extension

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

// tasks.plan is disclosed and consented to by name; the routes it opens are in extmgr's test.
func TestTasksPlanScopeIsConsentedToByName(t *testing.T) {
	if InEveryScope(ScopeTasksPlan) {
		t.Fatal("legacy EveryScope must not include tasks.plan")
	}
	if !slices.Contains(HubScopes, ScopeTasksPlan) {
		t.Fatal("HubScopes must list tasks.plan for install disclosure")
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		title, ok := ScopeTitleIn(lang, ScopeTasksPlan)
		if !ok || title == "" {
			t.Fatalf("tasks.plan missing scope title in %s", lang)
		}
	}

	// Permissions digest changes when tasks.plan is requested so install/upgrade consent cannot skip it.
	base := &Manifest{ID: "workbench", Version: "1.0.0", Permissions: Permissions{Hub: []string{ScopeTodosRead}}}
	withPlan := &Manifest{ID: "workbench", Version: "1.0.0", Permissions: Permissions{Hub: []string{ScopeTodosRead, ScopeTasksPlan}}}
	if Digest(base) == Digest(withPlan) {
		t.Fatal("adding tasks.plan did not change permissions_digest")
	}
}
