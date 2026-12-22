package main

import (
	"log"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/opsterms"
)

// installOpsTerms loads the deployment-local ops term list (environment, ENKEEP_AUDIT_OPS_TERMS_FILE and
// dataDir/audit-ops-terms.local.txt) and installs it for runbook classification. Only the count is logged, never
// the terms. With nothing configured the list is empty and classification uses the generic patterns alone.
func installOpsTerms(dataDir string) {
	terms, err := opsterms.Load(dataDir)
	if err != nil {
		log.Printf("enkeep-memory: local ops terms: %v", err)
	}
	opsterms.Install(terms)
	if len(terms) > 0 {
		log.Printf("enkeep-memory: %d local ops terms loaded", len(terms))
	}
}
