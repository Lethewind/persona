// Package dispatchwaitpg is the Postgres persistence and trusted-source adapter for the
// dispatchwait condition-wait state machine.
//
// It owns the durable Store implementation (atomic insert and row-locked CAS), the wake outbox
// committed in the same transaction as the open->hit transition, the real supervised-jobs reader,
// and the idempotent outbox relay. It contains no policy, no settings registration, no scheduler
// and no root-package wiring: the hub assembly constructs these types behind the default-off wait
// switch and owns the production entrypoint and wake delivery.
//
//persona:layer application
package dispatchwaitpg
