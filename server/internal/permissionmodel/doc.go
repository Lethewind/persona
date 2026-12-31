// Package permissionmodel is the additive 3+1 orthogonal permission policy engine of Phase 1A:
// the trigger trust ceiling, the three capability tracks, the three preset profiles, the declarative
// capability registry, the pure single-point evaluator, and the lossless legacy migration mapper.
//
// The evaluator is deterministic and performs no I/O; it reads the given request, policy and
// registry and returns the strictest verdict across every touched track intersected with the
// trigger trust ceiling and any inherited ceiling. The data shapes and closed sets live in the
// contract subpackage modelwire and are aliased here.
//
//persona:layer library
package permissionmodel
