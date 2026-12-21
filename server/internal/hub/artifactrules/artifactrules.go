// Package artifactrules holds the Hub-free pure rules for published artifacts: platform-route and method
// predicates, owner-cookie identity and framing, response security headers, state query parameter parsing,
// ReturnTo validation, page online status, caller permission rules, state JSON projections and error/status
// mappings, origin canonicalization and CSRF verdict, the banner injection, HTML path classification, runtime
// injection and secret-content scanning, bundle ingestion (MIME allowlist, path/credential hygiene, manifest
// and ZIP extraction validation, content digest), and the expiry/source-kind selection rules.
//
// The Hub root package keeps the HTTP handlers, *Hub state/Store/Bus, rate limiters, locks and route assembly;
// it calls these rules through their exported entry points. Keeping the rules here makes the security boundary
// independently testable and shrinks the Hub root package.
//
//persona:layer library
package artifactrules
