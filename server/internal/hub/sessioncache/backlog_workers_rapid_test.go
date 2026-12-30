package sessioncache

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"pgregory.net/rapid"
)

// The socket reader owns the model. A canceled fetch can still return a successful
// page, and the writer can stall between chunks. Neither gate observes cancellation.
func TestRapidBacklogWorkerTransitions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// rapid reads testing.T.Deadline on a real clock only.
		type virtualTB struct{ *testing.T }
		rapid.Check(virtualTB{t}, func(rt *rapid.T) {
			type delivery struct {
				key           [2]string
				id            byte
				fetch, resume chan struct{}
				ctx           context.Context
				betweenChunks bool
			}
			var workers BacklogWorkers
			socket, disconnect := context.WithCancel(t.Context())
			current := make(map[[2]string]*delivery)
			var pending []*delivery
			var got, want []byte
			var started int
			var exited atomic.Int32
			defer func() {
				disconnect()
				for _, job := range pending {
					if !job.betweenChunks {
						close(job.fetch)
					}
					close(job.resume)
				}
				workers.Wait()
			}()

			start := func(key [2]string) {
				started++
				job := &delivery{key: key, id: byte(started), fetch: make(chan struct{}), resume: make(chan struct{})}
				current[key] = job
				pending = append(pending, job)
				workers.Start(socket, key, func() {}, func(ctx context.Context) {
					defer exited.Add(1)
					job.ctx = ctx
					var cache Cache
					cache.RunBacklog(ctx, NewKey(key[0], key[1]), Session{}, key[1], 1, false, false, false, 2, BacklogRetryPolicy{}, NewBacklogCallbacks(
						func(_ context.Context, _ map[string]any, out *Page) error {
							<-job.fetch
							*out = reconcileAfterPage("history", 1, 2, false, assistantItem(2, "reply"))
							return nil
						},
						func(Page, bool, bool) bool {
							QueueBacklog(ctx, [][]byte{{job.id}, {job.id}}, func(frame []byte) bool {
								got = append(got, frame[0])
								<-job.resume
								return true
							})
							return false
						},
						func(int, error) { rt.Error("unexpected backlog error frame") },
					))
				})
				synctest.Wait()
			}
			advance := func() {
				i := rapid.IntRange(0, len(pending)-1).Draw(rt, "completion")
				job := pending[i]
				live := current[job.key] == job
				if live {
					want = append(want, job.id)
				}
				if !job.betweenChunks {
					close(job.fetch)
				}
				if live && !job.betweenChunks {
					job.betweenChunks = true
				} else {
					close(job.resume)
					pending = slices.Delete(pending, i, i+1)
					if live {
						delete(current, job.key)
					}
				}
				synctest.Wait()
			}
			check := func() {
				for _, job := range pending {
					live := current[job.key] == job
					if job.ctx == nil || (job.ctx.Err() == nil) != live {
						rt.Fatalf("delivery %d for %v: expected active=%v", job.id, job.key, live)
					}
				}
				if !slices.Equal(got, want) || int(exited.Load()) != started-len(pending) {
					rt.Fatalf("frames %v, want %v; exited %d of %d, pending %d", got, want, exited.Load(), started, len(pending))
				}
			}

			keys := [][2]string{{"m", "a"}, {"m", "b"}, {"n", "a"}}
			start(keys[0])
			check()
			steps := rapid.IntRange(1, 32).Draw(rt, "disconnect after")
			for range steps {
				key := rapid.SampledFrom(keys).Draw(rt, "key")
				switch rapid.SampledFrom([]string{"subscribe", "unsubscribe", "complete"}).Draw(rt, "action") {
				case "subscribe":
					start(key) // Also replaces an existing subscription on this key.
				case "unsubscribe":
					delete(current, key)
					workers.Cancel(key)
					synctest.Wait()
				case "complete":
					if len(pending) > 0 {
						advance()
					}
				}
				check()
			}

			clear(current)
			disconnect()
			joined := make(chan int, 1)
			go func() {
				workers.Wait()
				joined <- int(exited.Load())
			}()
			synctest.Wait()
			check()
			for len(pending) > 0 {
				select {
				case n := <-joined:
					rt.Fatalf("Wait returned with %d of %d deliveries exited", n, started)
				default:
				}
				advance()
				check()
			}
			select {
			case n := <-joined:
				if n != started {
					rt.Fatalf("Wait joined %d deliveries, want %d", n, started)
				}
			default:
				rt.Fatal("Wait still blocked after the last delivery")
			}
			synctest.Wait()
			check()
		})
	})
}
