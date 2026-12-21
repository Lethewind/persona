package dispatchwaitpg

import (
	"github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchwait"
)

// NewService builds the state machine over the Postgres store and binds the real
// background_task reader together with any hub-supplied readers. It is the one-line construction
// the hub assembly calls from its composition root; the hub owns the wait switch and the wake
// sink. The background_task kind is always bound to supervised_jobs.
func NewService(db TxRunner, extraReaders map[string]dispatchwait.Reader, opts ...dispatchwait.Option) (*dispatchwait.Service, *Store, error) {
	store, err := NewStore(db)
	if err != nil {
		return nil, nil, err
	}
	router := dispatchwait.NewRouterReader().
		Register(dispatchwait.KindBackground, NewBackgroundTaskReader(db))
	for kind, reader := range extraReaders {
		if reader != nil {
			router.Register(kind, reader)
		}
	}
	allOpts := append([]dispatchwait.Option{dispatchwait.WithReader(router)}, opts...)
	svc, err := dispatchwait.New(store, allOpts...)
	if err != nil {
		return nil, nil, err
	}
	return svc, store, nil
}
