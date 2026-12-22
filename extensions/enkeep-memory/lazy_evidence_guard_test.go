package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestNoDirectLazyEvidenceAccess is a static AST guard that prevents serve-mode
// read/derived paths from directly reading *entry.Entry.Evidence or invoking
// lazy-unsafe entry/settle helpers on potentially dehydrated entries.
//
// In split-v5 serve mode (LazyEvidence=true), entries with >= 2 evidence rows
// keep only a single representative row in memory; full rows live in the
// evidence sidecar behind store.State.EntryEvidence(e) and precomputed O(1)
// accessors (EntryHard, EntryScore, EntrySelfFact, EntryPersonFact,
// EntryIsUntrustedAgentOnly, EntryClockOf, EntryPassesBand0SecondaryGate,
// EntryEvidenceCount, EntryEvidenceHasQuote, EntryEvidenceMinDay, etc.).
func TestNoDirectLazyEvidenceAccess(t *testing.T) {
	// Read/derived packages that MUST stay 100% allowlist-free for both direct
	// Entry.Evidence access and lazy-unsafe helper calls.
	strictReadOnlyPackages := []string{
		"internal/overview/",
		"internal/portrait/",
		"internal/ledger/",
		"internal/memsrc/",
		"internal/profile/",
		"internal/recall/",
		"internal/readings/",
		"internal/ovmigrate/",
		"internal/selfcard/",
	}

	// Minimal allowlist of non-store, non-entry production functions that
	// legitimately access (*entry.Entry).Evidence directly. Every entry requires
	// an explicit reason; stale entries fail the test so the list never rots.
	allowedDirectEntryEvidence := map[string]map[string]string{
		// Offline CLI fallback when no ClaimsSource callback is provided.
		"applicability_import_cli.go": {
			"applicabilityMainMatchIndexed": "offline CLI fallback when ClaimsSource.EntryEvidence is nil",
		},
		// Offline compaction / event-log conversion CLI opens stores with LazyEvidence=false.
		"compact_cli.go": {
			"digestOfEntry":                  "offline compact CLI operates on eagerly loaded entries",
			"convertEventToV2":               "offline compact CLI diffs eagerly loaded event entries",
			"canonicalizeEntryQuotesForHash": "offline compact CLI copies eagerly loaded entry evidence for quote hashing",
			"compactState":                   "offline compact CLI externalizes inline quotes on eagerly loaded store",
		},
		// Offline evaluation helper builds a new sliced Entry copy populated from st.EntryEvidence.
		"hardeval_l1.go": {
			"sliceStateBeforeOpt": "assigns filtered slice onto newly constructed Entry copy",
		},
		// Offline history purge CLI opens stores with LazyEvidence=false.
		"history_cli.go": {
			"runHistoryPurge": "offline history purge CLI operates on eagerly loaded entries",
		},
		// History commit stages freshly synthesized entries before they enter State.
		"history_wiring.go": {
			"CommitHistoryUnit": "validates freshly produced history entries prior to store insertion",
		},
		// Memory profiler intentionally measures resident in-memory Evidence slice sizes and runs offline simulation.
		"memprof.go": {
			"entrySize":            "memprof measures resident in-memory Entry.Evidence bytes",
			"estimateStateModules": "memprof counts resident in-memory Entry.Evidence rows",
			"runMemprofProd":       "offline memprof simulation zeroes Entry.Evidence on local benchmark copy",
		},
		// Offline v0.5 migration CLI opens stores with LazyEvidence=false and mutates Evidence in place.
		"migrate_v05.go": {
			"RunMigrateV05Phase1": "offline v0.5 migration CLI mutates eagerly loaded entries",
		},
		// Offline cold-tier verification CLI hashes full serialized entries opened eagerly.
		"tier_cold_cli.go": {
			"entryHash": "offline cold-tier verification CLI hashes eagerly loaded entries",
		},
		// Stateless fallback / freshly constructed synthetic merge candidate in internal/curate.
		"internal/curate/applicability_merge.go": {
			"evidenceMatchesEntryBirthChannel": "stateless helper wrapper; state-aware callers use channelBornExplicitGlobalInState",
		},
		"internal/curate/applicability_merge_decide.go": {
			"buildOrderIndependentCandidate": "writes merged evidence onto freshly constructed read-only candidate Entry",
		},
		// Write/recovery paths operating on eagerly hydrated entries (holdAllLedgers / mutateEntry / new entries).
		"internal/curate/claims_recovery.go": {
			"RecoverClaimsFromEvents": "offline/startup event-log recovery runs on eagerly hydrated store entries",
		},
		"internal/curate/claims_write.go": {
			"buildClaimObservations":                 "write-path helper called on hydrated or newly constructed entries",
			"initNewEntryClaimsWithOpts":             "initializes Claims on newly constructed Entry before insertion",
			"finishSightingClaimsWithOpts":           "updates Claims on mutated entry hydrated via mutateEntry",
			"mergeClaimsForEntryMerge":               "merges Claims on hydrated entries inside Merge/mutateEntry",
			"recordExpiredRetiredSightingWithOpts":   "appends sighting to hydrated entry inside mutateEntry",
			"AfterForget":                            "updates Claims on hydrated entry after forget mutation",
			"RestoreBackup":                          "updates Claims on hydrated entry during backup restore",
			"updateEntryClaimsAfterProposalEvidence": "updates Claims on hydrated entry after proposal mutation",
		},
		"internal/curate/daily.go": {
			"stampAndTrackRecordingEntries": "mutates Evidence version fields strictly after c.mutateEntry(id) hydrates the entry",
		},
		"internal/curate/entries.go": {
			"observePrimaryWithClaimsLocked": "mutates newly constructed or hydrated entry during observe",
			"mergeSightingDeltaCoreWithOpts": "mutates hydrated entry inside mutateEntry",
			"mergeSighting":                  "merges evidence into hydrated entry inside mutateEntry",
			"occurrences":                    "write-path helper on hydrated entries",
			"recountOwn":                     "recomputes Kinds/Count on hydrated entry after mutation",
			"applyEventPatch":                "applies event-log patch to hydrated entry during replay",
			"forgetEntriesWithDropped":       "mutates hydrated entries during forget pass",
			"Merge":                          "merges two hydrated entries under store write lock",
		},
		"internal/curate/migrate.go": {
			"legacyMemory": "offline legacy migration constructs new Entry evidence",
		},
		"internal/curate/observe.go": {
			"checkObservation": "populates Evidence on freshly constructed observation Entry",
			"worldEntry":       "populates Evidence on freshly constructed world Entry",
		},
		"internal/curate/proposals.go": {
			"applyHighLeverage": "mutates hydrated entry inside mutateEntry during proposal apply",
		},
		"internal/curate/seeds.go": {
			"seedNew":    "populates Evidence on freshly constructed seed Entry",
			"updateSeed": "mutates hydrated seed entry inside mutateEntry",
		},
		"internal/curate/settle_v2.go": {
			"primaryEvidenceCoord":                "stateless wrapper; state-aware callers use CorrectionEventForVerdictInState",
			"EntryToSettleRecord":                 "stateless wrapper; state-aware callers use EntryToSettleRecordInState",
			"EntryToSettleRecordWithClaimsSource": "fallback when ClaimsSource.EntryEvidence is nil",
			"entryFirstEvidenceDay":               "stateless wrapper; ClaimsSource path uses entryFirstEvidenceDayFrom",
		},
		"internal/curate/thresholds.go": {
			"EntryAllHistoryEvidence": "stateless predicate; state-aware callers use State.EntryAllHistoryEvidence",
			"HistoryFreeOccurrences":  "stateless predicate; state-aware callers use HistoryFreeOccurrencesInState",
		},
		"internal/curate/types.go": {
			"applyExtractV2": "stamps extract v2 metadata onto freshly constructed observation Entry",
		},
		// Stateless fallbacks when caller omits State / EntryEvidence / EntryEvidenceCount callback.
		"internal/exitline/exitline.go": {
			"claimsReadingCacheKey": "fallback when ClaimsSource.EntryEvidenceCount is nil",
		},
		"internal/people/card.go": {
			"evidenceOf": "fallback when people.Input.EntryEvidence is nil",
		},
		"internal/settle/applicability.go": {
			"ApplicabilityFromEntry": "stateless wrapper; state-aware callers use ApplicabilityFromEntryWithEvidence",
		},
		"internal/settle/applicability_claims.go": {
			"ctxEntryEvidenceCount": "fallback when ClaimsContext.EntryEvidenceCount is nil",
			"readEntryClaimsRaw":    "fallback when ClaimsContext.EntryEvidence is nil and synthetic copy assignment",
		},
		// History offline projection/purge operates on freshly synthesized entries or eager CLI stores.
		"internal/history/project.go": {
			"historyEntryToRecordWithValue": "projects freshly synthesized history Entry before persistence",
		},
		"internal/history/purge.go": {
			"hasAnyHistoryEvidence":   "offline history purge operates on eagerly loaded store entries",
			"entryAllHistoryEvidence": "offline history purge operates on eagerly loaded store entries",
			"PurgeHistoryEraEntries":  "offline history purge mutates eagerly loaded store entries",
		},
		// Signals writes newly constructed issue entries.
		"internal/signals/ledger.go": {
			"fileIssues": "appends evidence onto freshly created or mutated issue Entry",
		},
	}

	// Lazy-unsafe helper functions that inspect e.Evidence internally without consulting store.State,
	// including second-order stateless wrappers across packages.
	lazyUnsafeHelpers := map[string]bool{
		"entry.Hard":                         true,
		"entry.Score":                        true,
		"entry.SelfFact":                     true,
		"entry.PersonFact":                   true,
		"entry.IsUntrustedAgentOnly":         true,
		"entry.ClockOf":                      true,
		"entry.HasDirectSelfCorrection":      true,
		"entry.Band0ExclusionReason":         true,
		"entry.PassesBand0SecondaryGate":     true,
		"entry.TemplateOnly":                 true,
		"entry.TemplateOnlyWith":             true,
		"entry.TemplateBacked":               true,
		"entry.TemplateBackedWith":           true,
		"entry.TemplateQuotes":               true,
		"entry.TemplateQuotesWith":           true,
		"entry.FindRootEntryExplicitHardCue": true,
		"entry.LegacyClaims":                 true,
		"settle.ApplicabilityFromEntry":      true,
		"export.Stable":                      true,
		"memsrc.Status":                      true,
		"memsrc.Rank":                        true,
		"memsrc.RankAsOf":                    true,
		"memsrc.LegacyRank":                  true,
		"curate.EntryHasExplicitGlobal":      true,
		"curate.EntryLegacyDefaultGlobal":    true,
		"curate.EntryAllHistoryEvidence":     true,
		"curate.HistoryOnlyRuleOrTrait":      true,
		"curate.EntryToSettleRecord":         true,
		"curate.CorrectionEventForVerdict":   true,
	}

	// Same-package unqualified calls to second-order stateless wrappers that must never be invoked
	// inside their own package (use the *InState / store.State variant instead).
	samePkgUnsafeHelpers := map[string]map[string]bool{
		"internal/memsrc/": {
			"Status":     true,
			"Rank":       true,
			"RankAsOf":   true,
			"LegacyRank": true,
		},
		"internal/curate/": {
			"EntryHasExplicitGlobal":    true,
			"EntryLegacyDefaultGlobal":  true,
			"scopePartyOf":              true,
			"EntryAllHistoryEvidence":   true,
			"HistoryOnlyRuleOrTrait":    true,
			"EntryToSettleRecord":       true,
			"CorrectionEventForVerdict": true,
		},
		"internal/export/": {
			"Stable": true,
		},
	}

	allowedLazyUnsafeHelpers := map[string]map[string]string{
		"internal/curate/applicability_merge_decide.go": {
			"DecideApplicabilityMerge": "operates on synthetic merged candidate cand built with entryEffectiveEvidence",
		},
		"internal/curate/claims_recovery.go": {
			"RecoverClaimsFromEvents": "offline/startup recovery runs on eagerly hydrated entries",
		},
		"internal/curate/claims_write.go": {
			"prepareHostClaimsForMutation": "called on hydrated entry inside mutateEntry",
			"mergeClaimsForEntryMerge":     "called on hydrated entries inside Merge",
		},
		"internal/curate/entries.go": {
			"observePrimaryWithClaimsLocked": "computes Clock on freshly constructed or hydrated entry",
		},
		"internal/curate/fast.go": {
			"RunFast": "evaluates freshly constructed fast-pass candidate before insertion",
		},
		"internal/curate/observe.go": {
			"checkObservation": "evaluates freshly constructed observation Entry before insertion",
		},
		"internal/export/export.go": {
			"stable": "stateless legacy export.Stable wrapper; Usable and profile use StableInState",
		},
		"internal/history/purge.go": {
			"PurgeHistoryEraEntries": "offline history purge runs on eagerly loaded store entries",
		},
		"internal/settle/applicability.go": {
			"entryPersonFact": "stateless wrapper; ApplicabilityFromEntryWithEvidence uses entryPersonFactWithEvidence",
		},
		"internal/settle/applicability_claims.go": {
			"ctxEntryPersonFact": "fallback when ClaimsContext.EntrySelfFact is nil",
			"readEntryClaimsRaw": "operates on evEntry copy already populated via ctx.EntryEvidence(e)",
		},
		"migrate_v05.go": {
			"RunMigrateV05Phase1": "offline v0.5 migration CLI operates on eagerly loaded store entries",
		},
	}

	// Verify strict read-only packages never sneak into either allowlist.
	for _, pfx := range strictReadOnlyPackages {
		for file := range allowedDirectEntryEvidence {
			if strings.HasPrefix(file, pfx) {
				t.Fatalf("strict read-only package %s must not appear in allowedDirectEntryEvidence (%s)", pfx, file)
			}
		}
		for file := range allowedLazyUnsafeHelpers {
			if strings.HasPrefix(file, pfx) {
				t.Fatalf("strict read-only package %s must not appear in allowedLazyUnsafeHelpers (%s)", pfx, file)
			}
		}
	}

	hitDirect := map[string]map[string]bool{}
	hitHelper := map[string]map[string]bool{}
	markHit := func(m map[string]map[string]bool, file, fn string) {
		if m[file] == nil {
			m[file] = map[string]bool{}
		}
		m[file][fn] = true
	}

	fset := token.NewFileSet()
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel := filepath.ToSlash(path)
		// internal/entry owns the Entry type; internal/store owns the lazy evidence sidecar & accessors.
		if strings.HasPrefix(rel, "internal/entry/") || strings.HasPrefix(rel, "internal/store/") {
			return nil
		}
		f, perr := parser.ParseFile(fset, path, nil, 0)
		if perr != nil {
			t.Errorf("parse %s: %v", rel, perr)
			return nil
		}
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			fnName := fd.Name.Name
			baseScope := newGuardScope(nil)
			baseScope.recordFieldList(fd.Recv)
			baseScope.recordFieldList(fd.Type.Params)
			baseScope.recordFieldList(fd.Type.Results)

			checkNode := func(n ast.Node, sc *guardScope) {
				switch node := n.(type) {
				case *ast.CallExpr:
					if sel, ok := node.Fun.(*ast.SelectorExpr); ok {
						if pkgID, ok := sel.X.(*ast.Ident); ok {
							qname := pkgID.Name + "." + sel.Sel.Name
							if lazyUnsafeHelpers[qname] {
								markHit(hitHelper, rel, fnName)
								if _, allowed := allowedLazyUnsafeHelpers[rel][fnName]; !allowed {
									pos := fset.Position(node.Pos())
									t.Errorf("%s:%d: %s calls lazy-unsafe helper %s; use store.State O(1) accessor or *WithEvidence/*InState variant", rel, pos.Line, fnName, qname)
								}
							}
						}
					} else if fnID, ok := node.Fun.(*ast.Ident); ok {
						for pfx, banned := range samePkgUnsafeHelpers {
							if strings.HasPrefix(rel, pfx) && banned[fnID.Name] {
								markHit(hitHelper, rel, fnName)
								if _, allowed := allowedLazyUnsafeHelpers[rel][fnName]; !allowed {
									pos := fset.Position(node.Pos())
									t.Errorf("%s:%d: %s calls same-package lazy-unsafe helper %s; use *InState or store.State accessor", rel, pos.Line, fnName, fnID.Name)
								}
								break
							}
						}
					}
				case *ast.SelectorExpr:
					if node.Sel.Name != "Evidence" {
						return
					}
					if sc.isEntryExpr(node.X) {
						markHit(hitDirect, rel, fnName)
						if _, allowed := allowedDirectEntryEvidence[rel][fnName]; !allowed {
							pos := fset.Position(node.Pos())
							t.Errorf("%s:%d: %s directly accesses Entry.Evidence; use st.EntryEvidence(e) or store.State O(1) accessor", rel, pos.Line, fnName)
						}
					}
				}
			}
			walkStmtWithScope(fd.Body, baseScope, checkNode)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk repo: %v", err)
	}

	// Reject stale allowlist entries so the allowlist remains exact and minimal.
	for file, fns := range allowedDirectEntryEvidence {
		for fn := range fns {
			if !hitDirect[file][fn] {
				t.Errorf("stale allowedDirectEntryEvidence entry: %s::%s no longer accesses Entry.Evidence directly", file, fn)
			}
		}
	}
	for file, fns := range allowedLazyUnsafeHelpers {
		for fn := range fns {
			if !hitHelper[file][fn] {
				t.Errorf("stale allowedLazyUnsafeHelpers entry: %s::%s no longer calls any lazy-unsafe helper", file, fn)
			}
		}
	}
}

type guardVarKind uint8

const (
	guardVarOther guardVarKind = iota
	guardVarEntry
	guardVarEntryCollection
)

type guardScope struct {
	parent *guardScope
	vars   map[string]guardVarKind
}

func newGuardScope(parent *guardScope) *guardScope {
	return &guardScope{parent: parent, vars: map[string]guardVarKind{}}
}

func (s *guardScope) set(name string, k guardVarKind) {
	if name == "" || name == "_" {
		return
	}
	s.vars[name] = k
}

func (s *guardScope) lookup(name string) (guardVarKind, bool) {
	for cur := s; cur != nil; cur = cur.parent {
		if k, ok := cur.vars[name]; ok {
			return k, true
		}
	}
	return guardVarOther, false
}

func (s *guardScope) recordFieldList(fl *ast.FieldList) {
	if fl == nil {
		return
	}
	for _, field := range fl.List {
		isEntry, isSlice := classifyEntryTypeExpr(field.Type)
		k := guardVarOther
		if isEntry {
			k = guardVarEntry
		} else if isSlice {
			k = guardVarEntryCollection
		}
		for _, name := range field.Names {
			s.set(name.Name, k)
		}
	}
}

func walkExprWithScope(expr ast.Expr, sc *guardScope, visit func(ast.Node, *guardScope)) {
	if expr == nil {
		return
	}
	ast.Inspect(expr, func(n ast.Node) bool {
		if n == nil {
			return false
		}
		if fl, ok := n.(*ast.FuncLit); ok {
			sub := newGuardScope(sc)
			sub.recordFieldList(fl.Type.Params)
			sub.recordFieldList(fl.Type.Results)
			walkStmtWithScope(fl.Body, sub, visit)
			return false
		}
		visit(n, sc)
		return true
	})
}

func walkStmtWithScope(stmt ast.Stmt, sc *guardScope, visit func(ast.Node, *guardScope)) {
	if stmt == nil {
		return
	}
	switch s := stmt.(type) {
	case *ast.BlockStmt:
		sub := newGuardScope(sc)
		for _, st := range s.List {
			walkStmtWithScope(st, sub, visit)
		}
	case *ast.DeclStmt:
		if gd, ok := s.Decl.(*ast.GenDecl); ok {
			for _, spec := range gd.Specs {
				if vs, ok := spec.(*ast.ValueSpec); ok {
					for _, val := range vs.Values {
						walkExprWithScope(val, sc, visit)
					}
					isEntry, isSlice := classifyEntryTypeExpr(vs.Type)
					for i, name := range vs.Names {
						k := guardVarOther
						if isEntry || (i < len(vs.Values) && sc.isEntryExpr(vs.Values[i])) {
							k = guardVarEntry
						} else if isSlice || (i < len(vs.Values) && sc.isEntryCollectionExpr(vs.Values[i])) {
							k = guardVarEntryCollection
						}
						sc.set(name.Name, k)
					}
				}
			}
		}
	case *ast.AssignStmt:
		for _, rhs := range s.Rhs {
			walkExprWithScope(rhs, sc, visit)
		}
		for _, lhs := range s.Lhs {
			walkExprWithScope(lhs, sc, visit)
		}
		for i, lhs := range s.Lhs {
			id, ok := lhs.(*ast.Ident)
			if !ok || id.Name == "_" {
				continue
			}
			if i < len(s.Rhs) {
				k := guardVarOther
				if sc.isEntryExpr(s.Rhs[i]) {
					k = guardVarEntry
				} else if sc.isEntryCollectionExpr(s.Rhs[i]) {
					k = guardVarEntryCollection
				}
				if s.Tok == token.DEFINE || k != guardVarOther {
					sc.set(id.Name, k)
				}
			}
		}
	case *ast.IfStmt:
		sub := newGuardScope(sc)
		walkStmtWithScope(s.Init, sub, visit)
		walkExprWithScope(s.Cond, sub, visit)
		walkStmtWithScope(s.Body, sub, visit)
		walkStmtWithScope(s.Else, sub, visit)
	case *ast.ForStmt:
		sub := newGuardScope(sc)
		walkStmtWithScope(s.Init, sub, visit)
		walkExprWithScope(s.Cond, sub, visit)
		walkStmtWithScope(s.Post, sub, visit)
		walkStmtWithScope(s.Body, sub, visit)
	case *ast.RangeStmt:
		walkExprWithScope(s.X, sc, visit)
		sub := newGuardScope(sc)
		if keyID, ok := s.Key.(*ast.Ident); ok {
			sub.set(keyID.Name, guardVarOther)
		}
		if valID, ok := s.Value.(*ast.Ident); ok {
			if sc.isEntryCollectionExpr(s.X) {
				sub.set(valID.Name, guardVarEntry)
			} else {
				sub.set(valID.Name, guardVarOther)
			}
		}
		walkStmtWithScope(s.Body, sub, visit)
	case *ast.SwitchStmt:
		sub := newGuardScope(sc)
		walkStmtWithScope(s.Init, sub, visit)
		walkExprWithScope(s.Tag, sub, visit)
		walkStmtWithScope(s.Body, sub, visit)
	case *ast.TypeSwitchStmt:
		sub := newGuardScope(sc)
		walkStmtWithScope(s.Init, sub, visit)
		walkStmtWithScope(s.Assign, sub, visit)
		walkStmtWithScope(s.Body, sub, visit)
	case *ast.SelectStmt:
		walkStmtWithScope(s.Body, newGuardScope(sc), visit)
	case *ast.CaseClause:
		for _, e := range s.List {
			walkExprWithScope(e, sc, visit)
		}
		sub := newGuardScope(sc)
		for _, st := range s.Body {
			walkStmtWithScope(st, sub, visit)
		}
	case *ast.CommClause:
		sub := newGuardScope(sc)
		walkStmtWithScope(s.Comm, sub, visit)
		for _, st := range s.Body {
			walkStmtWithScope(st, sub, visit)
		}
	case *ast.LabeledStmt:
		walkStmtWithScope(s.Stmt, sc, visit)
	case *ast.ExprStmt:
		walkExprWithScope(s.X, sc, visit)
	case *ast.ReturnStmt:
		for _, r := range s.Results {
			walkExprWithScope(r, sc, visit)
		}
	case *ast.DeferStmt:
		walkExprWithScope(s.Call, sc, visit)
	case *ast.GoStmt:
		walkExprWithScope(s.Call, sc, visit)
	case *ast.SendStmt:
		walkExprWithScope(s.Chan, sc, visit)
		walkExprWithScope(s.Value, sc, visit)
	case *ast.IncDecStmt:
		walkExprWithScope(s.X, sc, visit)
	}
}

func classifyEntryTypeExpr(expr ast.Expr) (isEntry bool, isCollection bool) {
	if expr == nil {
		return false, false
	}
	switch t := expr.(type) {
	case *ast.StarExpr:
		e, _ := classifyEntryTypeExpr(t.X)
		return e, false
	case *ast.SelectorExpr:
		if pkg, ok := t.X.(*ast.Ident); ok && pkg.Name == "entry" && t.Sel.Name == "Entry" {
			return true, false
		}
	case *ast.ArrayType:
		e, _ := classifyEntryTypeExpr(t.Elt)
		return false, e
	case *ast.MapType:
		e, _ := classifyEntryTypeExpr(t.Value)
		return false, e
	}
	return false, false
}

func (s *guardScope) isEntryCollectionExpr(expr ast.Expr) bool {
	if expr == nil {
		return false
	}
	switch x := expr.(type) {
	case *ast.Ident:
		k, _ := s.lookup(x.Name)
		return k == guardVarEntryCollection
	case *ast.SelectorExpr:
		if x.Sel.Name == "Entries" {
			if id, ok := x.X.(*ast.Ident); ok && slices.Contains([]string{"res", "page", "surface", "sc", "selfCard", "surf"}, id.Name) {
				return false
			}
			return true
		}
	case *ast.CallExpr:
		if id, ok := x.Fun.(*ast.Ident); ok {
			if slices.Contains([]string{"EntriesOf", "pickFacts", "expandEntryForHydration"}, id.Name) {
				return true
			}
		}
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
			if slices.Contains([]string{"EntriesOf", "entries"}, sel.Sel.Name) {
				return true
			}
		}
	}
	return false
}

func (s *guardScope) isEntryExpr(expr ast.Expr) bool {
	if expr == nil {
		return false
	}
	switch x := expr.(type) {
	case *ast.Ident:
		k, _ := s.lookup(x.Name)
		return k == guardVarEntry
	case *ast.ParenExpr:
		return s.isEntryExpr(x.X)
	case *ast.StarExpr:
		return s.isEntryExpr(x.X)
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			return s.isEntryExpr(x.X)
		}
	case *ast.CompositeLit:
		e, _ := classifyEntryTypeExpr(x.Type)
		return e
	case *ast.IndexExpr:
		if s.isEntryCollectionExpr(x.X) {
			return true
		}
		if sel, ok := x.X.(*ast.SelectorExpr); ok && sel.Sel.Name == "Entries" {
			return true
		}
		if id, ok := x.X.(*ast.Ident); ok && (id.Name == "entries" || id.Name == "backing") {
			return true
		}
	case *ast.SelectorExpr:
		if x.Sel.Name == "Entry" {
			if id, ok := x.X.(*ast.Ident); ok && id.Name == "p" {
				return true
			}
		}
		if x.Sel.Name == "e" || x.Sel.Name == "entry" || x.Sel.Name == "ent" {
			return true
		}
	case *ast.CallExpr:
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
			if slices.Contains([]string{"MutateEntry", "mutateEntry", "mutateEntryPtr"}, sel.Sel.Name) {
				return true
			}
		}
	}
	return false
}
